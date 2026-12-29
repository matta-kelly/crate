package fetch_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/fetch"
	"github.com/matta-kelly/crate/internal/ship"
)

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

func blob(layout, digest string) string {
	return filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
}

// The fetch command's output: a source and its digest a line. Blank lines go; the same item twice is one.
func TestParseReadsASourceAndItsDigestALine(t *testing.T) {
	d := sum([]byte("x"))
	got, err := fetch.Parse("ghcr.io/o/app-quadlets " + d + "\n\nhttps://example.com/a.tar.gz  " + d + "\nghcr.io/o/app-quadlets " + d + "\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []fetch.Item{{Source: "ghcr.io/o/app-quadlets", Digest: d}, {Source: "https://example.com/a.tar.gz", Digest: d}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("expected %v, got %v", want, got)
	}
}

// A line that is not a source and a sha256 digest is refused, and the error names the line.
func TestParseRefusesALineThatIsNotASourceAndADigest(t *testing.T) {
	for _, line := range []string{"ghcr.io/o/a", "ghcr.io/o/a sha256:abc", "ghcr.io/o/a md5:" + strings.Repeat("0", 64), "a b c"} {
		if _, err := fetch.Parse(line + "\n"); err == nil || !strings.Contains(err.Error(), "line 1") {
			t.Errorf("%q: expected an error that names line 1, got %v", line, err)
		}
	}
}

// A URL's file is kept by its digest, and a second fetch of it downloads nothing.
func TestAFileIsKeptByItsDigestAndFetchedOnce(t *testing.T) {
	body := []byte("a tarball")
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		w.Write(body)
	}))
	defer srv.Close()
	layout := t.TempDir()
	f := fetch.Fetcher{Layout: layout}
	items := []fetch.Item{{Source: srv.URL + "/a.tar.gz", Digest: sum(body)}}
	for range 2 {
		if err := f.Fetch(context.Background(), items); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(blob(layout, sum(body))); err != nil || string(got) != string(body) {
		t.Errorf("the blob: expected %q, got %q, %v", body, got, err)
	}
	if n := gets.Load(); n != 1 {
		t.Errorf("the downloads: expected 1, got %d", n)
	}
}

// What one fetch got, the next has without its source, in a layout of its own. The same digest at another source is asked of
// that source, so a pin that names the wrong one is refused as before.
func TestAFetchedItemIsKeptForTheNextLayout(t *testing.T) {
	body := []byte("a tarball")
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		if r.URL.Path != "/a" {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	defer srv.Close()
	kept := filepath.Join(t.TempDir(), "kept")
	get := func(path string) (string, error) {
		f := fetch.Fetcher{Layout: t.TempDir(), Kept: kept}
		err := f.Fetch(context.Background(), []fetch.Item{{Source: srv.URL + path, Digest: sum(body)}})
		got, _ := os.ReadFile(blob(f.Layout, sum(body)))
		return string(got), err
	}
	for range 3 {
		if got, err := get("/a"); err != nil || got != string(body) {
			t.Fatalf("expected %q, got %q, %v", body, got, err)
		}
	}
	if n := gets.Load(); n != 1 {
		t.Errorf("the downloads for three layouts: expected 1, got %d", n)
	}
	if _, err := get("/another"); err == nil {
		t.Error("the same digest at a source that has it not: expected a refusal, got none")
	}
	// spoiled on the disk: it does not reach a layout, and is fetched and kept again
	if err := os.Chmod(blob(kept, sum(body)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blob(kept, sum(body)), []byte("a tarbalL"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := gets.Load()
	for range 2 {
		if got, err := get("/a"); err != nil || got != string(body) {
			t.Fatalf("after the kept one was spoiled: expected %q, got %q, %v", body, got, err)
		}
	}
	if n := gets.Load() - before; n != 1 {
		t.Errorf("the downloads after the kept one was spoiled: expected 1, got %d", n)
	}
}

// Above its size, what is kept is emptied before the next is kept.
func TestWhatIsKeptIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat(r.URL.Path, 1000))
	}))
	defer srv.Close()
	kept := filepath.Join(t.TempDir(), "kept")
	for i := range 10 {
		path := fmt.Sprintf("/%d", i)
		f := fetch.Fetcher{Layout: t.TempDir(), Kept: kept, KeptMax: 5000}
		if err := f.Fetch(context.Background(), []fetch.Item{{Source: srv.URL + path, Digest: sum([]byte(strings.Repeat(path, 1000)))}}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(kept, "blobs", "sha256"))
	if err != nil || len(entries) == 0 || len(entries) > 3 {
		t.Errorf("the kept blobs of 2000 bytes, with 5000 at most: expected 1 to 3, got %d, %v", len(entries), err)
	}
}

// Fetches at once, each with a layout of its own, share what is kept, while it is emptied under them too.
func TestFetchesAtOnceShareWhatIsKept(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat(r.URL.Path, 1000))
	}))
	defer srv.Close()
	var items []fetch.Item
	for i := range 10 {
		path := fmt.Sprintf("/%d", i)
		items = append(items, fetch.Item{Source: srv.URL + path, Digest: sum([]byte(strings.Repeat(path, 1000)))})
	}
	for _, max := range []int64{0, 5000} {
		kept := filepath.Join(t.TempDir(), "kept")
		var all sync.WaitGroup
		for range 8 {
			layout := t.TempDir()
			all.Go(func() {
				for range 5 {
					if err := (fetch.Fetcher{Layout: layout, Kept: kept, KeptMax: max}).Fetch(context.Background(), items); err != nil {
						t.Errorf("at most %d: %v", max, err)
					}
				}
				for _, item := range items {
					if data, err := os.ReadFile(blob(layout, item.Digest)); err != nil || sum(data) != item.Digest {
						t.Errorf("at most %d: %s in the layout: %v", max, item.Source, err)
					}
				}
			})
		}
		all.Wait()
	}
}

// A file whose body is not its digest is refused, and nothing is kept by that digest.
func TestAFileThatIsNotItsDigestIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("tampered")) }))
	defer srv.Close()
	layout := t.TempDir()
	want := sum([]byte("the real one"))
	err := fetch.Fetcher{Layout: layout}.Fetch(context.Background(), []fetch.Item{{Source: srv.URL + "/a", Digest: want}})
	if err == nil {
		t.Fatal("expected a refusal, got none")
	}
	if _, err := os.Stat(blob(layout, want)); err == nil {
		t.Errorf("the blob: expected none, found one")
	}
}

// An artifact is fetched by its digest from a real registry, with its manifest and each blob it refers to.
func TestAnArtifactIsFetchedByItsDigestWithAllItRefersTo(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatalf("this test runs a registry on real podman: %v", err)
	}
	name := fmt.Sprintf("crate-fetch-test-registry-%d", os.Getpid())
	image := "docker.io/library/registry@sha256:46faa9a1ae6813194b53921a370f2f4f8c5e1aae228a89bceafef5847a6a3278"
	if out, err := exec.Command("podman", "run", "-d", "--name", name, "-p", "127.0.0.1::5000", image).CombinedOutput(); err != nil {
		t.Fatalf("the registry: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-v", "-t", "0", name).Run() })
	out, err := exec.Command("podman", "port", name, "5000/tcp").Output()
	if err != nil {
		t.Fatal(err)
	}
	port := strings.TrimSpace(string(out))
	reg := "localhost:" + port[strings.LastIndex(port, ":")+1:]
	for range 50 {
		if resp, err := http.Get("http://" + reg + "/v2/"); err == nil {
			resp.Body.Close()
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	auth := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(auth, []byte(`{"auths":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pushed, err := ship.PushArtifact(context.Background(), []ship.File{{Name: "app.kube", Data: []byte("[Kube]\n")}},
		ship.Quadlets(reg+"/o/app"), "https://github.com/o/app", "abc", time.Unix(0, 0), "7", auth)
	if err != nil {
		t.Fatal(err)
	}
	layout := t.TempDir()
	f := fetch.Fetcher{Layout: layout, Login: auth, Plain: ship.Plain}
	if err := f.Fetch(context.Background(), []fetch.Item{{Source: reg + "/o/app-quadlets", Digest: pushed.Digest}}); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(blob(layout, pushed.Digest))
	if err != nil || string(manifest) != string(pushed.Manifest) {
		t.Fatalf("the manifest: expected the pushed one, got %q, %v", manifest, err)
	}
	entries, err := os.ReadDir(filepath.Join(layout, "blobs", "sha256"))
	if err != nil || len(entries) != 3 {
		t.Errorf("the blobs: expected the manifest, its config and its layer, got %d, %v", len(entries), err)
	}
	if _, err := os.Stat(filepath.Join(layout, "oci-layout")); err != nil {
		t.Errorf("the layout: expected an OCI image layout, %v", err)
	}

	// kept, it needs no registry: with this one gone, another layout has the manifest and both blobs
	kept := filepath.Join(t.TempDir(), "kept")
	items := []fetch.Item{{Source: reg + "/o/app-quadlets", Digest: pushed.Digest}}
	if err := (fetch.Fetcher{Layout: t.TempDir(), Kept: kept, Login: auth, Plain: ship.Plain}).Fetch(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("podman", "stop", "-t", "0", name).CombinedOutput(); err != nil {
		t.Fatalf("the registry's stop: %v: %s", err, out)
	}
	layout = t.TempDir()
	if err := (fetch.Fetcher{Layout: layout, Kept: kept, Plain: ship.Plain}).Fetch(context.Background(), items); err != nil {
		t.Fatalf("with the registry gone: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(layout, "blobs", "sha256")); err != nil || len(entries) != 3 {
		t.Errorf("the blobs with the registry gone: expected 3, got %d, %v", len(entries), err)
	}
}

// A digest the registry does not hold is refused, and the error names the source.
func TestAnArtifactTheRegistryDoesNotHoldIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	reg := strings.Replace(strings.TrimPrefix(srv.URL, "http://"), "127.0.0.1", "localhost", 1)
	f := fetch.Fetcher{Layout: t.TempDir(), Plain: ship.Plain}
	err := f.Fetch(context.Background(), []fetch.Item{{Source: reg + "/o/app-quadlets", Digest: sum([]byte("m"))}})
	if err == nil || !strings.Contains(err.Error(), "o/app-quadlets") {
		t.Errorf("expected an error that names the source, got %v", err)
	}
}

// The login is where podman keeps it: REGISTRY_AUTH_FILE, then the runtime folder, then the config folder; none is "".
func TestLoginFileIsWherePodmanKeepsTheLogin(t *testing.T) {
	runtime, config := t.TempDir(), t.TempDir()
	t.Setenv("REGISTRY_AUTH_FILE", "")
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	t.Setenv("XDG_CONFIG_HOME", config)
	if got, err := fetch.LoginFile(); err != nil || got != "" {
		t.Errorf("no login: expected none, got %q, %v", got, err)
	}
	for _, place := range []string{filepath.Join(config, "containers", "auth.json"), filepath.Join(runtime, "containers", "auth.json")} {
		if err := os.MkdirAll(filepath.Dir(place), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(place, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := fetch.LoginFile(); err != nil || got != place {
			t.Errorf("expected %q, got %q, %v", place, got, err)
		}
	}
	named := filepath.Join(t.TempDir(), "named.json")
	if err := os.WriteFile(named, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REGISTRY_AUTH_FILE", named)
	if got, err := fetch.LoginFile(); err != nil || got != named {
		t.Errorf("REGISTRY_AUTH_FILE first: expected %q, got %q, %v", named, got, err)
	}
}
