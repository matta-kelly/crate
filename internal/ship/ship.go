// Package ship publishes an app of a green main: the image its check built and ran, and its run files beside it, each
// tagged with the build number of the last main that changed the app, so what a node runs is what crate tested. The image goes by podman push; the run files go as an
// OCI artifact, one deterministic tar.gz layer, packed and pushed by oras-go, the library under the oras CLI.
// The node side of the artifact is monkeydo's (lanes/releases: fetchArtifact, and the unpack in releases.go).
package ship

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/content/memory"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// The artifact's parts. The layer's title is the name a node saves it by, and its .tar.gz says to unpack it.
const (
	LayerMediaType = ocispec.MediaTypeImageLayerGzip
	SourceKey      = "org.opencontainers.image.source"
	RevisionKey    = "org.opencontainers.image.revision"
	VersionKey     = "org.opencontainers.image.version"
	CreatedKey     = ocispec.AnnotationCreated
)

// Annotations is what says which commit a shipped image or artifact came from: the source (left out when empty), the
// commit as the revision, and the commit time as the created time (RFC 3339, UTC). The image and the run files carry
// the same three.
func Annotations(source, revision string, created time.Time) map[string]string {
	annotations := map[string]string{CreatedKey: created.UTC().Format(time.RFC3339), RevisionKey: revision}
	if source != "" {
		annotations[SourceKey] = source
	}
	return annotations
}

// ImageFlags are the podman build flags that stamp an image with annotations (Annotations): each on its manifest, in the
// OCI format, and the source also as a label; and with version, when it is not "", as the label
// org.opencontainers.image.version, which bootc shows as image.version. podman build keeps the base image's annotations
// and labels (podman 5.4 has no flag to drop them), so ours are set by name and take their place. The keep of an app and a
// declared image's publish both stamp by this.
func ImageFlags(annotations map[string]string, version string) []string {
	keys := make([]string, 0, len(annotations))
	for key := range annotations {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	flags := []string{"--format", "oci"}
	for _, key := range keys {
		flags = append(flags, "--annotation", key+"="+annotations[key])
	}
	if source := annotations[SourceKey]; source != "" {
		flags = append(flags, "--label", SourceKey+"="+source)
	}
	if version != "" {
		flags = append(flags, "--label", VersionKey+"="+version)
	}
	return flags
}

// Tag is the tag of a main's image and run files: its build number, the count of main's first-parent commits up to
// it. Main only moves forward, so a later main has a larger number, and an update bot orders the tags as versions.
// The commit itself is the run files' revision.
func Tag(build int) string { return strconv.Itoa(build) }

// Target is where an artifact goes and what it is: its repository, its artifact type, and its one layer's title.
type Target struct {
	Repository, Type, Title string
}

// Quadlets is the target of an app's run files: the image's repository, then -quadlets; the type
// application/vnd.<name>.quadlets.v1; the layer quadlets.tar.gz.
func Quadlets(publish string) Target {
	return Target{publish + "-quadlets", "application/vnd." + path.Base(publish) + ".quadlets.v1", "quadlets.tar.gz"}
}

// Program is the target of a declared artifact, a program at a version: publish itself; the type
// application/vnd.<name>.v1; the layer <name>.tar.gz.
func Program(publish string) Target {
	name := path.Base(publish)
	return Target{publish, "application/vnd." + name + ".v1", name + ".tar.gz"}
}

// Source is the https URL of a GitHub remote, as the image's source names it: git@github.com:o/r.git and
// https://github.com/o/r.git both give https://github.com/o/r.
func Source(remote string) string {
	s := strings.TrimSuffix(strings.TrimSpace(remote), ".git")
	if rest, ok := strings.CutPrefix(s, "git@"); ok {
		host, p, _ := strings.Cut(rest, ":")
		return "https://" + host + "/" + p
	}
	if rest, ok := strings.CutPrefix(s, "ssh://git@"); ok {
		return "https://" + rest
	}
	return s
}

// Pin is the line a node's releases file takes for the run files: name, tag, repository, manifest digest.
func Pin(name, tag, artifact, digest string) string {
	return fmt.Sprintf("%s %s %s %s", name, tag, artifact, digest)
}

var version = regexp.MustCompile(`:VERSION$`)

// File is one file of an artifact: its path in the artifact, its bytes, and whether it runs (mode 0755, else 0644).
type File struct {
	Name string
	Data []byte
	Exec bool
}

// Stamp puts tag in place of the :VERSION that ends each Image= line of the .container files, and each image: line of
// the .yaml files (a definition's containers). A VERSION left anywhere
// after is an error that names its file and line, so a release names only the image it ships. The files come back
// sorted by name.
func Stamp(files []File, tag string) ([]File, error) {
	if len(files) == 0 {
		return nil, errors.New("the run files: the folder holds none")
	}
	stamped := make([]File, 0, len(files))
	for _, f := range files {
		lines := strings.Split(string(f.Data), "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
			if (strings.HasSuffix(f.Name, ".container") && strings.HasPrefix(trimmed, "Image=")) ||
				(strings.HasSuffix(f.Name, ".yaml") && strings.HasPrefix(trimmed, "image:")) {
				lines[i] = version.ReplaceAllString(strings.TrimRight(line, " \t\r"), ":"+tag)
			}
			if strings.Contains(lines[i], "VERSION") {
				return nil, fmt.Errorf("the run files: %s line %d still holds VERSION: %s", f.Name, i+1, strings.TrimSpace(lines[i]))
			}
		}
		stamped = append(stamped, File{Name: f.Name, Data: []byte(strings.Join(lines, "\n"))})
	}
	sort.Slice(stamped, func(i, j int) bool { return stamped[i].Name < stamped[j].Name })
	return stamped, nil
}

// Definition is a definition's run files as a node's Quadlet folder takes them, beside every other app's: app.yaml as
// <name>.yaml, prod.yaml as <name>.prod.yaml, and <name>.kube, which plays them. The app's own <name>.kube holds its
// unit settings, the same on every node (its isolation, its registry login, what it waits for, its start on boot), and
// ships as it is; an app with none gets one that only plays the two. The node's drop-in for <name>.kube adds the
// node's own lines: its network, its published port, its order after the node's services.
func Definition(name string, files []File) ([]File, error) {
	kube := name + ".kube"
	renamed := map[string]string{"app.yaml": name + ".yaml", "prod.yaml": name + ".prod.yaml", kube: kube}
	var out []File
	for _, f := range files {
		to, ok := renamed[f.Name]
		if !ok {
			return nil, fmt.Errorf("the run files: %s is not app.yaml, prod.yaml or %s", f.Name, kube)
		}
		out = append(out, File{Name: to, Data: f.Data})
	}
	if !slices.ContainsFunc(out, func(f File) bool { return f.Name == kube }) {
		out = append(out, File{Name: kube, Data: []byte(fmt.Sprintf(
			"# %s, as its definition runs it: crate ships this file with the two it plays\n[Kube]\nYaml=%s\nConfigMap=%s\n",
			name, renamed["app.yaml"], renamed["prod.yaml"]))})
	} else if err := plays(out, kube, renamed["app.yaml"], renamed["prod.yaml"]); err != nil {
		return nil, err
	}
	if len(out) != 3 {
		return nil, errors.New("the run files: a definition ships app.yaml and prod.yaml")
	}
	return out, nil
}

// plays refuses an app's own .kube that does not play the two files it ships with: its [Kube] section must have
// exactly one Yaml=, naming the definition, and exactly one ConfigMap=, naming production's values.
func plays(files []File, kube, yaml, configMap string) error {
	i := slices.IndexFunc(files, func(f File) bool { return f.Name == kube })
	section, got := "", map[string][]string{}
	for _, line := range strings.Split(string(files[i].Data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok && section == "[Kube]" && (key == "Yaml" || key == "ConfigMap") {
			got[key] = append(got[key], value)
		}
	}
	for key, want := range map[string]string{"Yaml": yaml, "ConfigMap": configMap} {
		if len(got[key]) != 1 || got[key][0] != want {
			return fmt.Errorf("the run files: %s's [Kube] must have one %s=%s, the file it ships with; it has %q", kube, key, want, got[key])
		}
	}
	return nil
}

// Pack is the files as a tar.gz that is the same bytes for the same files: sorted by name, owner and group 0, mode
// 0644 (0755 for one that runs), time 0, and a gzip header with no name and no time.
func Pack(files []File) ([]byte, error) {
	sorted := append([]File(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	for _, f := range sorted {
		mode := int64(0o644)
		if f.Exec {
			mode = 0o755
		}
		hdr := &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     f.Name,
			Mode:     mode,
			Size:     int64(len(f.Data)),
			ModTime:  time.Unix(0, 0),
			Format:   tar.FormatUSTAR,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Pushed is the artifact a push made: its manifest's digest, and the manifest itself.
type Pushed struct {
	Digest   string
	Manifest []byte
}

// Package packs the artifact in store, and tags it: one layer, the files, titled as t says; t's artifact type; the
// source; the commit as its revision; and the commit's time as its created time, so the same commit packs the same
// manifest.
func Package(ctx context.Context, store *memory.Store, layer []byte, t Target, source, revision string, created time.Time, tag string) (ocispec.Descriptor, error) {
	desc := content.NewDescriptorFromBytes(LayerMediaType, layer)
	desc.Annotations = map[string]string{ocispec.AnnotationTitle: t.Title}
	if err := store.Push(ctx, desc, bytes.NewReader(layer)); err != nil {
		return ocispec.Descriptor{}, err
	}
	manifest, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, t.Type, oras.PackManifestOptions{
		Layers:              []ocispec.Descriptor{desc},
		ManifestAnnotations: Annotations(source, revision, created),
	})
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	return manifest, store.Tag(ctx, manifest, tag)
}

// PushArtifact packs the files and pushes them to t's repository as tag, with the login for its registry in authfile
// (podman's auth.json, the same format as docker's config).
func PushArtifact(ctx context.Context, files []File, t Target, source, revision string, created time.Time, tag, authfile string) (Pushed, error) {
	creds, err := credentials.NewFileStore(authfile)
	if err != nil {
		return Pushed{}, fmt.Errorf("the push login %s: %w", authfile, err)
	}
	layer, err := Pack(files)
	if err != nil {
		return Pushed{}, err
	}
	store := memory.New()
	desc, err := Package(ctx, store, layer, t, source, revision, created, tag)
	if err != nil {
		return Pushed{}, err
	}
	repo, err := remote.NewRepository(t.Repository)
	if err != nil {
		return Pushed{}, err
	}
	repo.PlainHTTP = Plain(t.Repository)
	repo.Client = &auth.Client{Client: retry.DefaultClient, Cache: auth.NewCache(), Credential: credentials.Credential(creds)}
	if _, err := oras.Copy(ctx, store, tag, repo, tag, oras.DefaultCopyOptions); err != nil {
		return Pushed{}, err
	}
	manifest, err := content.FetchAll(ctx, store, desc)
	if err != nil {
		return Pushed{}, err
	}
	return Pushed{Digest: desc.Digest.String(), Manifest: manifest}, nil
}

// Plain says the registry of ref is this machine's own, reached over plain HTTP: localhost or 127.0.0.1, as docker
// treats them. Every other registry is reached over TLS.
func Plain(ref string) bool {
	host, _, _ := strings.Cut(ref, "/")
	host, _, _ = strings.Cut(host, ":")
	return host == "localhost" || host == "127.0.0.1"
}

// Login says authfile is there to push with: a file, not a folder. A missing one is the error the publish names.
func Login(authfile string) error {
	info, err := os.Stat(authfile)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("no push login at %s: the registry's write token goes there (podman's auth.json format)", authfile)
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("the push login %s is a folder", authfile)
	}
	return nil
}

// AuthFile is the push login: $XDG_CONFIG_HOME/crate/push-auth.json, ~/.config when it is unset. Only the publish
// reads it; a check, a postsubmit and a workspace never mount it or see it.
func AuthFile() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = home + "/.config"
	}
	return dir + "/crate/push-auth.json"
}
