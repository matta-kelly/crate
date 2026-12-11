package ship

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/content/memory"
)

func TestStampPutsTheTagInEachImageLine(t *testing.T) {
	files, err := Stamp([]File{
		{Name: "app.container", Data: []byte("[Container]\nImage=ghcr.io/o/app:VERSION\nExec=serve\n")},
		{Name: "app-migrate.container", Data: []byte("[Container]\nImage=ghcr.io/o/app:VERSION  \n")},
		{Name: "app.network", Data: []byte("[Network]\n")},
	}, "412")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	if got := strings.Join(names, " "); got != "app-migrate.container app.container app.network" {
		t.Fatalf("files in order: %s", got)
	}
	if got := string(files[1].Data); got != "[Container]\nImage=ghcr.io/o/app:412\nExec=serve\n" {
		t.Fatalf("stamped: %q", got)
	}
	if got := string(files[0].Data); got != "[Container]\nImage=ghcr.io/o/app:412\n" {
		t.Fatalf("stamped, trailing space: %q", got)
	}
}

func TestStampPutsTheTagInEachImageOfADefinition(t *testing.T) {
	files, err := Stamp([]File{
		{Name: "app.yaml", Data: []byte("spec:\n  initContainers:\n    - name: migrate\n      image: ghcr.io/o/app:VERSION\n  containers:\n    - image: ghcr.io/o/app:VERSION\n      name: app\n")},
		{Name: "prod.yaml", Data: []byte("kind: ConfigMap\n")},
	}, "412")
	if err != nil {
		t.Fatal(err)
	}
	want := "spec:\n  initContainers:\n    - name: migrate\n      image: ghcr.io/o/app:412\n  containers:\n    - image: ghcr.io/o/app:412\n      name: app\n"
	if got := string(files[0].Data); got != want {
		t.Fatalf("stamped: %q", got)
	}
}

func TestADefinitionShipsAsAKubeAndTheTwoFilesItPlays(t *testing.T) {
	files, err := Definition("shop", []File{{Name: "app.yaml", Data: []byte("kind: Pod\n")}, {Name: "prod.yaml", Data: []byte("kind: ConfigMap\n")}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range files {
		got[f.Name] = string(f.Data)
	}
	if got["shop.yaml"] != "kind: Pod\n" || got["shop.prod.yaml"] != "kind: ConfigMap\n" || len(got) != 3 {
		t.Fatalf("files: %v", got)
	}
	if kube := got["shop.kube"]; !strings.Contains(kube, "[Kube]\nYaml=shop.yaml\nConfigMap=shop.prod.yaml\n") {
		t.Fatalf("shop.kube: %q", kube)
	}
	if _, err := Definition("shop", []File{{Name: "app.yaml"}}); err == nil {
		t.Fatal("a definition with no prod.yaml: expected a refusal")
	}
}

func TestAnAppsOwnKubeShipsAsItIs(t *testing.T) {
	own := "[Unit]\nRequires=secrets-fetch.service\n\n[Kube]\nYaml=shop.yaml\nConfigMap=shop.prod.yaml\nUserNS=auto\n\n[Install]\nWantedBy=multi-user.target\n"
	files, err := Definition("shop", []File{
		{Name: "app.yaml", Data: []byte("kind: Pod\n")},
		{Name: "prod.yaml", Data: []byte("kind: ConfigMap\n")},
		{Name: "shop.kube", Data: []byte(own)},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range files {
		got[f.Name] = string(f.Data)
	}
	if got["shop.kube"] != own || len(got) != 3 {
		t.Fatalf("files: %v", got)
	}
}

func TestAnAppsOwnKubeMustPlayTheFilesItShipsWith(t *testing.T) {
	for name, kube := range map[string]string{
		"no Yaml":             "[Kube]\nConfigMap=shop.prod.yaml\n",
		"another Yaml":        "[Kube]\nYaml=app.yaml\nConfigMap=shop.prod.yaml\n",
		"two ConfigMaps":      "[Kube]\nYaml=shop.yaml\nConfigMap=shop.prod.yaml\nConfigMap=other.yaml\n",
		"outside [Kube] only": "[Unit]\nYaml=shop.yaml\nConfigMap=shop.prod.yaml\n[Kube]\n",
	} {
		_, err := Definition("shop", []File{
			{Name: "app.yaml", Data: []byte("kind: Pod\n")},
			{Name: "prod.yaml", Data: []byte("kind: ConfigMap\n")},
			{Name: "shop.kube", Data: []byte(kube)},
		})
		if err == nil {
			t.Errorf("%s: expected a refusal", name)
		}
	}
}

func TestStampRefusesAVersionLeftOver(t *testing.T) {
	for name, files := range map[string][]File{
		"in the middle of an image": {{Name: "app.container", Data: []byte("Image=ghcr.io/o/app:VERSION-x\n")}},
		"in another key":            {{Name: "app.container", Data: []byte("Image=ghcr.io/o/app:VERSION\nEnvironment=V=VERSION\n")}},
		"in a file that is no unit": {{Name: "app.container", Data: []byte("Image=x:VERSION\n")}, {Name: "notes.txt", Data: []byte("VERSION\n")}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Stamp(files, "412"); err == nil || !strings.Contains(err.Error(), "still holds VERSION") {
				t.Fatalf("expected a refusal that names VERSION, got %v", err)
			}
		})
	}
	if _, err := Stamp(nil, "1"); err == nil {
		t.Fatal("no files: expected a refusal")
	}
}

func TestPackIsTheSameBytesForTheSameFiles(t *testing.T) {
	a, err := Pack([]File{{Name: "b.container", Data: []byte("B")}, {Name: "a.container", Data: []byte("A")}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	b, err := Pack([]File{{Name: "a.container", Data: []byte("A")}, {Name: "b.container", Data: []byte("B")}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("two packs of the same files differ")
	}
	zr, err := gzip.NewReader(bytes.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	if zr.Name != "" || !zr.ModTime.IsZero() {
		t.Fatalf("the gzip header has a name %q or a time %v", zr.Name, zr.ModTime)
	}
	tr := tar.NewReader(zr)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" || h.ModTime.Unix() != 0 || h.Mode != 0o644 {
			t.Fatalf("%s: uid %d gid %d uname %q gname %q time %v mode %o", h.Name, h.Uid, h.Gid, h.Uname, h.Gname, h.ModTime, h.Mode)
		}
		names = append(names, h.Name)
	}
	if strings.Join(names, " ") != "a.container b.container" {
		t.Fatalf("names: %v", names)
	}
}

// A file that runs is packed 0755, so a program unpacked on a node runs.
func TestPackExec(t *testing.T) {
	layer, err := Pack([]File{{Name: "x/bin/x", Data: []byte("#!/bin/sh\n"), Exec: true}, {Name: "x/VERSION", Data: []byte("1\n")}})
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(layer))
	if err != nil {
		t.Fatal(err)
	}
	modes := map[string]int64{}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		modes[h.Name] = h.Mode
	}
	if modes["x/bin/x"] != 0o755 || modes["x/VERSION"] != 0o644 {
		t.Fatalf("modes: %v", modes)
	}
}

// The node's side of the contract is monkeydo's lanes/releases: fetchArtifact fetches the manifest by its pinned
// digest as application/vnd.oci.image.manifest.v1+json, and needs one layer or more, each with a sha256 digest, saved
// by its org.opencontainers.image.title; the unpack in releases.go opens a layer whose title ends in .tar.gz. This
// test holds the manifest to exactly those fields, and to the rest of the shape the brief names.
func TestTheManifestIsTheShapeMonkeydoFetches(t *testing.T) {
	ctx := context.Background()
	layer, err := Pack([]File{{Name: "app.container", Data: []byte("Image=x:1\n")}})
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 11, 18, 12, 0, 0, 0, time.FixedZone("x", -8*3600))
	store := memory.New()
	desc, err := Package(ctx, store, layer, Quadlets("ghcr.io/o/landl-dash"), "https://github.com/o/landl-dash", "0123456789abcdef", created, "1")
	if err != nil {
		t.Fatal(err)
	}
	data, err := content.FetchAll(ctx, store, desc)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if desc.Digest.String() != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatal("the pin's digest is not the manifest's bytes'")
	}
	var m struct {
		MediaType    string `json:"mediaType"`
		ArtifactType string `json:"artifactType"`
		Config       struct {
			MediaType string `json:"mediaType"`
		} `json:"config"`
		Layers []struct {
			MediaType   string            `json:"mediaType"`
			Digest      string            `json:"digest"`
			Annotations map[string]string `json:"annotations"`
		} `json:"layers"`
		Annotations map[string]string `json:"annotations"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	// monkeydo's contract.
	if m.MediaType != "application/vnd.oci.image.manifest.v1+json" {
		t.Errorf("mediaType %q", m.MediaType)
	}
	if len(m.Layers) != 1 {
		t.Fatalf("%d layers, want 1", len(m.Layers))
	}
	lsum := sha256.Sum256(layer)
	if m.Layers[0].Digest != "sha256:"+hex.EncodeToString(lsum[:]) {
		t.Errorf("the layer's digest %q is not its bytes' sha256", m.Layers[0].Digest)
	}
	if title := m.Layers[0].Annotations["org.opencontainers.image.title"]; title != "quadlets.tar.gz" {
		t.Errorf("the layer's title %q", title)
	}
	// The rest of the shape.
	if m.ArtifactType != "application/vnd.landl-dash.quadlets.v1" {
		t.Errorf("artifactType %q", m.ArtifactType)
	}
	if m.Layers[0].MediaType != "application/vnd.oci.image.layer.v1.tar+gzip" {
		t.Errorf("the layer's media type %q", m.Layers[0].MediaType)
	}
	if m.Config.MediaType != "application/vnd.oci.empty.v1+json" {
		t.Errorf("config media type %q", m.Config.MediaType)
	}
	if m.Annotations["org.opencontainers.image.source"] != "https://github.com/o/landl-dash" {
		t.Errorf("source %q", m.Annotations["org.opencontainers.image.source"])
	}
	if m.Annotations["org.opencontainers.image.revision"] != "0123456789abcdef" {
		t.Errorf("revision %q", m.Annotations["org.opencontainers.image.revision"])
	}
	if m.Annotations["org.opencontainers.image.created"] != "2026-11-18T20:00:00Z" {
		t.Errorf("created %q", m.Annotations["org.opencontainers.image.created"])
	}
	// The image and the artifact carry the same three annotations.
	want := Annotations("https://github.com/o/landl-dash", "0123456789abcdef", created)
	for key, value := range want {
		if m.Annotations[key] != value {
			t.Errorf("%s: the artifact has %q, the image takes %q", key, m.Annotations[key], value)
		}
	}
	// The same commit packs the same manifest.
	again, err := Package(ctx, memory.New(), layer, Quadlets("ghcr.io/o/landl-dash"), "https://github.com/o/landl-dash", "0123456789abcdef", created, "1")
	if err != nil {
		t.Fatal(err)
	}
	if again.Digest != desc.Digest {
		t.Error("two packs of the same commit differ")
	}
}

func TestTheNamesAndThePin(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:matta-kelly/landl-dash.git":     "https://github.com/matta-kelly/landl-dash",
		"https://github.com/matta-kelly/landl-dash.git": "https://github.com/matta-kelly/landl-dash",
		"ssh://git@github.com/matta-kelly/landl-dash":   "https://github.com/matta-kelly/landl-dash",
	} {
		if got := Source(in); got != want {
			t.Errorf("Source(%q) = %q", in, got)
		}
	}
	if Tag(412) != "412" {
		t.Error(Tag(412))
	}
	if q := Quadlets("ghcr.io/o/x"); q != (Target{"ghcr.io/o/x-quadlets", "application/vnd.x.quadlets.v1", "quadlets.tar.gz"}) {
		t.Errorf("Quadlets: %+v", q)
	}
	if p := Program("ghcr.io/o/x"); p != (Target{"ghcr.io/o/x", "application/vnd.x.v1", "x.tar.gz"}) {
		t.Errorf("Program: %+v", p)
	}
	if got := Pin("x", "412", "ghcr.io/o/x-quadlets", "sha256:ab"); got != "x 412 ghcr.io/o/x-quadlets sha256:ab" {
		t.Error(got)
	}
	if !Plain("localhost:5000/x") || !Plain("127.0.0.1:5000/x") || Plain("ghcr.io/o/x") {
		t.Error("Plain")
	}
}

// With no source, the annotations hold the revision and the created time alone; the time is the commit's, in UTC.
func TestAnnotationsLeaveOutAnEmptySource(t *testing.T) {
	when := time.Date(2026, 11, 18, 22, 0, 0, 0, time.FixedZone("x", 2*3600))
	got := Annotations("", "abc", when)
	want := map[string]string{
		"org.opencontainers.image.revision": "abc",
		"org.opencontainers.image.created":  "2026-11-18T20:00:00Z",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s: got %q, want %q", key, got[key], value)
		}
	}
}

// An app's build and a declared image's publish stamp by one function: the OCI format, each annotation by name in order,
// the source as a label, and a version label when there is one.
func TestImageFlagsStampAnnotationsAndLabels(t *testing.T) {
	created := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	got := strings.Join(ImageFlags(Annotations("https://github.com/o/r", "abc", created), "412"), " ")
	want := "--format oci --annotation org.opencontainers.image.created=2026-12-10T22:00:00Z " +
		"--annotation org.opencontainers.image.revision=abc --annotation org.opencontainers.image.source=https://github.com/o/r " +
		"--label org.opencontainers.image.source=https://github.com/o/r --label org.opencontainers.image.version=412"
	if got != want {
		t.Errorf("flags:\n got %s\nwant %s", got, want)
	}
	if got := strings.Join(ImageFlags(Annotations("", "abc", created), ""), " "); strings.Contains(got, "--label") {
		t.Errorf("an image with no source and no version has no label: %s", got)
	}
}
