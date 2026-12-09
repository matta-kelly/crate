package gate

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/matta-kelly/crate/internal/github/githubtest"
)

// npmFixture is a repo with ship = "npm" on crate, its first main tagged v0.1.0 and the next v0.1.1, and a GitHub copy that has the tags
// given. Its stand-in API takes each release whole, and logs each file put on one.
func npmFixture(t *testing.T, onGitHub ...string) (*fixture, *[]string) {
	t.Helper()
	f := newFixture(t, "ship = \"npm\"\n")
	github := filepath.Join(t.TempDir(), "owner", "name.git")
	f.git(f.client, "init", "-q", "--bare", "-b", "main", github)
	f.git(f.repo.Bare, "remote", "add", "github", github)
	f.git(f.repo.Bare, "tag", "v0.1.0", "main")
	f.write("file", "two\n")
	f.git(f.client, "commit", "-qam", "fix: two")
	f.git(f.client, "push", "-q", f.repo.Bare, "main")
	f.git(f.repo.Bare, "tag", "v0.1.1", "main")
	for _, tag := range onGitHub {
		f.git(f.repo.Bare, "push", "-q", github, "refs/tags/"+tag)
	}
	var mu sync.Mutex
	var attached []string
	var api *githubtest.API
	api = githubtest.Serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/name/releases":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "tag_name": body["tag_name"], "draft": true,
				"html_url": "page", "upload_url": api.URL + "/uploads/" + body["tag_name"].(string) + "{?name}"})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/uploads/"):
			data, _ := io.ReadAll(r.Body)
			attached = append(attached, strings.TrimPrefix(r.URL.Path, "/uploads/")+" "+r.URL.Query().Get("name")+" "+string(data))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("{}"))
		case r.Method == http.MethodPatch:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "draft": false, "html_url": "page"})
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	return f, &attached
}

// keep writes a check's kept tarball of tag at main.
func (f *fixture) keep(tag, name, data string) {
	f.t.Helper()
	dir := f.repo.keptPack(f.git(f.repo.Bare, "rev-parse", "main"), tag)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// The newest version's kept tarball goes on its GitHub release, once: the version is then handled, and its kept
// tarball gone.
func TestTheKeptTarballGoesOnTheVersionsRelease(t *testing.T) {
	f, attached := npmFixture(t, "v0.1.0", "v0.1.1")
	f.keep("v0.1.1", "pkg-0.1.1.tgz", "tarball")
	var out bytes.Buffer
	if err := f.repo.Npm(&out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if err := f.repo.Npm(&out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if got := strings.Join(*attached, ","); got != "v0.1.1 pkg-0.1.1.tgz tarball" {
		t.Errorf("expected the tarball on v0.1.1's release, once, got %q\n%s", got, out.String())
	}
	if _, err := os.Stat(f.repo.keptPack(f.git(f.repo.Bare, "rev-parse", "main"), "v0.1.1")); !os.IsNotExist(err) {
		t.Errorf("expected the kept tarball gone once attached, got %v", err)
	}
}

// A tag not on GitHub yet gets no release (one would make the tag from GitHub's default branch): the run fails, and
// the next start tries again.
func TestATagNotOnGitHubWaits(t *testing.T) {
	f, attached := npmFixture(t, "v0.1.0")
	f.keep("v0.1.1", "pkg-0.1.1.tgz", "tarball")
	var out bytes.Buffer
	if err := f.repo.Npm(&out); err == nil || len(*attached) != 0 || !strings.Contains(out.String(), "not on GitHub yet") {
		t.Errorf("expected a failure and nothing attached, got %v, %v\n%s", err, *attached, out.String())
	}
	if len(f.repo.npmWork()) != 1 {
		t.Errorf("expected v0.1.1 still to do, got %v", f.repo.npmWork())
	}
}

// A version with no kept tarball (tagged before crate packed it) gets no release, says so, and is handled.
func TestAVersionWithNoKeptTarballGetsNoRelease(t *testing.T) {
	f, attached := npmFixture(t, "v0.1.0", "v0.1.1")
	var out bytes.Buffer
	if err := f.repo.Npm(&out); err != nil || len(*attached) != 0 || !strings.Contains(out.String(), "publish it by hand") {
		t.Errorf("expected nothing attached and why, got %v, %v\n%s", err, *attached, out.String())
	}
	if len(f.repo.npmWork()) != 0 {
		t.Errorf("expected nothing left to do, got %v", f.repo.npmWork())
	}
}
