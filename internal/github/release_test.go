package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/matta-kelly/crate/internal/github"
	"github.com/matta-kelly/crate/internal/github/githubtest"
)

// releases stands in for GitHub's releases of owner/name: it keeps them, and logs each call that changes one.
type releases struct {
	mu    sync.Mutex
	url   string
	rels  []map[string]any
	calls []string
	data  map[string]string // each uploaded asset's bytes, by name
}

func (s *releases) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	const repo = "/repos/owner/name/releases"
	if r.Method != http.MethodGet {
		s.calls = append(s.calls, r.Method+" "+strings.TrimPrefix(r.URL.Path, repo))
	}
	find := func(id string) map[string]any {
		for _, rel := range s.rels {
			if fmt.Sprint(rel["id"]) == id {
				return rel
			}
		}
		return nil
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == repo:
		_ = json.NewEncoder(w).Encode(s.rels)
	case r.Method == http.MethodPost && r.URL.Path == repo:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := len(s.rels) + 1
		rel := map[string]any{"id": id, "tag_name": body["tag_name"], "draft": body["draft"],
			"html_url":   "https://github.com/owner/name/releases/tag/" + fmt.Sprint(body["tag_name"]),
			"upload_url": fmt.Sprintf("%s/uploads/%d/assets{?name,label}", s.url, id), "assets": []any{}}
		s.rels = append(s.rels, rel)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(rel)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/uploads/"):
		rel := find(strings.Split(r.URL.Path, "/")[2])
		name := r.URL.Query().Get("name")
		data, _ := io.ReadAll(r.Body)
		s.data[name] = string(data)
		rel["assets"] = append(rel["assets"].([]any), map[string]any{"id": 99, "name": name, "state": "uploaded"})
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 99})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, repo+"/assets/"):
		for _, rel := range s.rels {
			var kept []any
			for _, a := range rel["assets"].([]any) {
				if fmt.Sprint(a.(map[string]any)["id"]) != strings.TrimPrefix(r.URL.Path, repo+"/assets/") {
					kept = append(kept, a)
				}
			}
			rel["assets"] = append([]any{}, kept...)
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPatch:
		rel := find(strings.TrimPrefix(r.URL.Path, repo+"/"))
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rel["draft"] = body["draft"]
		_ = json.NewEncoder(w).Encode(rel)
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

func serveReleases(t *testing.T) *releases {
	s := &releases{data: map[string]string{}}
	api := githubtest.Serve(t, s)
	s.url = api.URL
	return s
}

// A version's release is made a draft, its file put on it, and only then published, so the workflow that publishes
// starts with the file there. A call again changes nothing.
func TestAReleaseIsPublishedOnlyWithItsFileOnIt(t *testing.T) {
	s := serveReleases(t)
	page, err := github.Release(context.Background(), "owner/name", "v1.2.3", "pkg-1.2.3.tgz", []byte("tarball"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "POST ,POST /uploads/1/assets,PATCH /1"; strings.Join(s.calls, ",") != want {
		t.Errorf("expected the calls %s, got %s", want, strings.Join(s.calls, ","))
	}
	if page != "https://github.com/owner/name/releases/tag/v1.2.3" || s.data["pkg-1.2.3.tgz"] != "tarball" ||
		s.rels[0]["draft"] != false {
		t.Errorf("expected the release published with the file, got %s %v %v", page, s.data, s.rels)
	}
	s.calls = nil
	if _, err := github.Release(context.Background(), "owner/name", "v1.2.3", "pkg-1.2.3.tgz", []byte("tarball")); err != nil || len(s.calls) != 0 {
		t.Errorf("a call again: expected no change, got %v, %v", s.calls, err)
	}
}

// A draft an earlier try left, with an upload that stopped half way, is taken up: the half asset deleted, the file
// put on, the draft published.
func TestADraftAnEarlierTryLeftIsTakenUp(t *testing.T) {
	s := serveReleases(t)
	s.rels = []map[string]any{{"id": 1, "tag_name": "v1.2.3", "draft": true, "html_url": "page",
		"upload_url": s.url + "/uploads/1/assets{?name,label}",
		"assets":     []any{map[string]any{"id": 7, "name": "pkg-1.2.3.tgz", "state": "starter"}}}}
	if _, err := github.Release(context.Background(), "owner/name", "v1.2.3", "pkg-1.2.3.tgz", []byte("tarball")); err != nil {
		t.Fatal(err)
	}
	if want := "DELETE /assets/7,POST /uploads/1/assets,PATCH /1"; strings.Join(s.calls, ",") != want {
		t.Errorf("expected the calls %s, got %s", want, strings.Join(s.calls, ","))
	}
}

// A release published without the file (made by hand) is not changed: a file put on it now would come after its
// workflow started.
func TestAPublishedReleaseWithoutTheFileIsAnError(t *testing.T) {
	s := serveReleases(t)
	s.rels = []map[string]any{{"id": 1, "tag_name": "v1.2.3", "draft": false, "html_url": "page",
		"upload_url": s.url + "/uploads/1/assets{?name,label}", "assets": []any{}}}
	_, err := github.Release(context.Background(), "owner/name", "v1.2.3", "pkg-1.2.3.tgz", []byte("tarball"))
	if err == nil || !strings.Contains(err.Error(), "published without pkg-1.2.3.tgz") || len(s.calls) != 0 {
		t.Errorf("expected an error and no change, got %v, %v", err, s.calls)
	}
}
