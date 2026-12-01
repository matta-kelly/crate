package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"oras.land/oras-go/v2/registry/remote/auth"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/ship"
)

const assetName = "crate-linux-amd64.tar.gz"

// assetFiles are the release's files: bin/crate (a static binary that says its version and commit), hooks/ (the git
// hooks, which run that binary), VERSION and COMMIT, with no folder before them. The asset and the artifact hold the
// same files.
func assetFiles(root string, v version, commit string) ([]ship.File, error) {
	scratch, err := os.MkdirTemp("", "crate-build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	binary := filepath.Join(scratch, "crate")
	_, err = run(call{name: "go build", limit: limit.Build(), stream: true, prog: "go",
		env: []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64"},
		args: []string{"build", "-trimpath", "-ldflags", fmt.Sprintf("-s -w -X main.version=%s -X main.commit=%s", v.number, commit),
			"-o", binary, "./cmd/crate"}})
	if err != nil {
		return nil, err
	}
	body, err := os.ReadFile(binary)
	if err != nil {
		return nil, err
	}
	pre, err := os.ReadFile(filepath.Join(root, "hooks", "pre-receive"))
	if err != nil {
		return nil, err
	}
	post, err := os.ReadFile(filepath.Join(root, "hooks", "post-receive"))
	if err != nil {
		return nil, err
	}
	return []ship.File{{Name: "bin/crate", Data: body, Exec: true}, {Name: "hooks/pre-receive", Data: pre, Exec: true},
		{Name: "hooks/post-receive", Data: post, Exec: true}, {Name: "VERSION", Data: []byte(v.number + "\n")},
		{Name: "COMMIT", Data: []byte(commit + "\n")}}, nil
}

// buildAsset puts the asset, the files as a tar.gz, in dist/ at the root of the repo, and gives its path.
func buildAsset(root string, files []ship.File) (string, error) {
	dist := filepath.Join(root, "dist")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dist, assetName)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		mode := int64(0o644)
		if f.Exec {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: f.Name, Mode: mode, Size: int64(len(f.Data))}); err != nil {
			return "", err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return "", err
		}
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	if err := gz.Close(); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, buf.Bytes(), 0o644)
}

// hasHooks says the asset at path holds hooks/.
func hasHooks(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
		if strings.HasPrefix(h.Name, "hooks/") {
			return true, nil
		}
	}
}

// putAsset puts the file on the release of the tag: the release is made when it is not there, and its asset
// replaced when it is, so a run that failed goes on from the step that failed.
func putAsset(tag, path, notes string) error {
	if _, err := release("view", tag); err == nil {
		_, err = release("upload", tag, "--clobber", path)
		return err
	}
	_, err := release("create", tag, "--verify-tag", "--title", tag, "--notes", notes, path)
	return err
}

// Artifact is the repository a release also goes to, as an OCI artifact: the server takes crate from it, by the pin
// in dazoo that Renovate moves. CRATE_RELEASE_ARTIFACT=off pushes none, for the tests of the release, which stand in
// for GitHub and have no registry.
const Artifact = "ghcr.io/matta-kelly/crate"

// pushArtifact pushes the files as Artifact:<version>, one tar.gz layer, crate.tar.gz, as crate's [[artifacts]] are
// pushed, with the operator's GitHub login (gh auth token, which needs write:packages), and gives the pin line: ""
// when CRATE_RELEASE_ARTIFACT=off.
func pushArtifact(v version, commit string, files []ship.File) (string, error) {
	if os.Getenv("CRATE_RELEASE_ARTIFACT") == "off" {
		return "", nil
	}
	token, err := run(call{name: "gh auth token", limit: limit.Git(), prog: "gh", args: []string{"auth", "token"}})
	if err != nil {
		return "", err
	}
	when, err := git("show", "-s", "--format=%cI", commit)
	if err != nil {
		return "", err
	}
	created, err := time.Parse(time.RFC3339, when)
	if err != nil {
		return "", err
	}
	host, _, _ := strings.Cut(Artifact, "/")
	cred := auth.StaticCredential(host, auth.Credential{Username: "x-access-token", Password: strings.TrimSpace(token)})
	ctx, cancel := context.WithTimeout(context.Background(), limit.Push())
	defer cancel()
	pushed, err := ship.PushArtifactAs(ctx, files, ship.Program(Artifact), "https://github.com/matta-kelly/crate", commit,
		created, v.number, cred)
	if err != nil {
		return "", fmt.Errorf("the push to %s:%s: %w (the login needs write:packages: gh auth refresh -s write:packages)", Artifact, v.number, err)
	}
	return ship.Pin("crate", v.number, Artifact, pushed.Digest), nil
}
