package status

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/github"
	"github.com/matta-kelly/crate/internal/github/githubtest"
)

func TestRepo(t *testing.T) {
	for remote, want := range map[string]string{
		"git@github.com:owner/name.git":     "owner/name",
		"ssh://git@github.com/owner/name":   "owner/name",
		"https://github.com/owner/name.git": "owner/name",
		"/tmp/x/github/a.git":               "github/a",
	} {
		if got, err := Repo(remote); err != nil || got != want {
			t.Errorf("Repo(%q) = %q, %v; want %q", remote, got, err, want)
		}
	}
	if _, err := Repo("name"); err == nil {
		t.Error("a remote with no owner is refused")
	}
}

func TestPost(t *testing.T) {
	var path, auth string
	var body map[string]string
	githubtest.Serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusCreated)
	}))

	if err := Post("owner/name", "abc", Failure, strings.Repeat("x", 200)); err != nil {
		t.Fatal(err)
	}
	if path != "/repos/owner/name/statuses/abc" || auth != "Bearer "+githubtest.Token {
		t.Errorf("path %q, auth %q", path, auth)
	}
	if body["state"] != Failure || body["context"] != Context || len([]rune(body["description"])) != 140 {
		t.Errorf("body %v", body)
	}
}

func TestPostRefused(t *testing.T) {
	githubtest.Serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Resource not accessible"}`, http.StatusForbidden)
	}))
	if err := Post("owner/name", "abc", Success, ""); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("a refused post is its error: %v", err)
	}
}

func TestPostNoApp(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := Post("owner/name", "abc", Success, ""); !errors.Is(err, github.ErrNoApp) {
		t.Errorf("no App login: %v", err)
	}
}
