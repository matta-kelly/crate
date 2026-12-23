package change_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/change"
)

// repo is a clone with a server, a worktree w beside it, and what the server says landed.
type repo struct {
	t    *testing.T
	dir  string
	sent string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	r := &repo{t: t, dir: t.TempDir()}
	for _, kv := range []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "XDG_STATE_HOME=" + r.at("state")} {
		name, value, _ := strings.Cut(kv, "=")
		t.Setenv(name, value)
	}
	r.sh(".", "git init -q --bare server.git; git init -q -b main clone; cd clone; echo 1 >code; printf 'build/\n*.env\n*.log\n!keep.log\n' >.gitignore; "+
		"git add .; git commit -qm init; git remote add server ../server.git; git worktree add -q -b w ../w; cd ../w; echo 2 >code; git commit -qam mine; "+
		"git push -q server HEAD:refs/landed/$(git rev-parse HEAD)")
	r.sent = r.sh("w", "git rev-parse HEAD")
	return r
}

func (r *repo) at(path string) string { return filepath.Join(r.dir, path) }

func (r *repo) sh(dir, script string) string {
	r.t.Helper()
	cmd := exec.Command("bash", "-euc", script)
	cmd.Dir = r.at(dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

// kept is the change of the folder, which has an id and a name, and whose folder is noted.
func (r *repo) kept(folder string) change.Home {
	r.t.Helper()
	h := r.open(folder)
	if err := h.Keep("name"); err != nil {
		r.t.Fatal(err)
	}
	held := hold(r.t, h.ID, true)
	if err := held.Settle(&h); err != nil {
		r.t.Fatal(err)
	}
	held.Release()
	return h
}

func (r *repo) open(folder string) change.Home {
	r.t.Helper()
	h, err := change.Open(r.at(folder))
	if err != nil {
		r.t.Fatal(err)
	}
	return h
}

// A folder is deleted after a land only when nothing in it would be lost. Each row is something that would be.
func TestALandedFolderIsKeptForWhatOnlyItHolds(t *testing.T) {
	for _, row := range []struct{ name, do, holds string }{
		{"nothing", "true", ""},
		{"what a rule of its commit ignores", "mkdir -p build/deep; echo x >build/deep/out.js", ""},
		{"a commit that another branch holds", "git checkout -q -b other; echo x >>code; git commit -qam other; git checkout -q w", ""},
		{"a new file", "echo x >new", "new"},
		{"an edit", "echo x >>code", "code"},
		{"a later commit", "echo x >>code; git commit -qam later", "is what landed"},
		{"a file that a rule not of the commit ignores", "mkdir notes; echo '*' >notes/.gitignore; echo x >notes/plan", "notes/plan"},
		{"a file that the person's own exclude ignores", "echo own >>../clone/.git/info/exclude; echo x >own", "own"},
		{"a file that a rule of its commit takes back", "echo x >keep.log", "keep.log"},
		{"an ignored file of settings", "echo K=1 >prod.env", "prod.env"},
		{"settings by another name, in an ignored folder", "mkdir build; echo K=1 >build/x.env.local", "build/x.env.local"},
		{"a repo in an ignored folder", "git init -q build/r", "build/r"},
		{"a bare repo in an ignored folder", "mkdir build; git init -q --bare build/b", "build/b"},
		{"a worktree in an ignored folder", "git worktree add -q -b inner build/wt", "build/wt"},
		{"a commit that only its reflog holds", "git checkout -q --detach; echo x >>code; git commit -qam lost; git checkout -q w", "no branch holds"},
		{"an edit hidden from git", "git update-index --assume-unchanged code; echo x >>code", "code"},
		{"another edit hidden from git", "git update-index --skip-worktree code; echo x >>code", "code"},
		{"a rebase under way", "mkdir $(git rev-parse --git-dir)/rebase-merge", "rebase-merge"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRepo(t)
			h := r.kept("w")
			r.sh("w", row.do)
			proof, err := h.Landed(r.sent)
			if row.holds == "" && err != nil || row.holds != "" && (err == nil || !strings.Contains(err.Error(), row.holds)) {
				t.Errorf("expected it kept for %q, got %v", row.holds, err)
			}
			held := hold(t, h.ID, true)
			if (proof.Of(held) == nil) != (row.holds == "") {
				t.Errorf("its proof says %v", proof.Of(held))
			}
		})
	}
	t.Run("a server that does not say it landed", func(t *testing.T) {
		r := newRepo(t)
		r.sh("w", "git push -q server :refs/landed/"+r.sent)
		if _, err := r.kept("w").Landed(r.sent); err == nil {
			t.Error("expected it kept")
		}
	})
	t.Run("a git that answers nothing", func(t *testing.T) {
		r := newRepo(t)
		h := r.kept("w")
		git, _ := exec.LookPath("git")
		r.sh(".", "mkdir bin; printf '#!/bin/sh\\ncase \"$*\" in *\" status \"*) exit 0;; esac\\nexec "+git+" \"$@\"\\n' >bin/git; chmod +x bin/git")
		t.Setenv("PATH", r.at("bin")+":"+os.Getenv("PATH"))
		if _, err := h.Landed(r.sent); err == nil {
			t.Error("expected it kept")
		}
	})
}

// An id is of one git directory: it moves with it, and a copy has none.
func TestAnIDIsOfOneGitDirectory(t *testing.T) {
	r := newRepo(t)
	w, clone := r.kept("w"), r.kept("clone")
	r.sh(".", "cp -a clone copy; mv clone moved; git -C moved worktree repair ../w; cp -a w w2")
	if h := r.open("moved"); h.ID != clone.ID || h.Name != "name" {
		t.Errorf("moved: expected %s, got %+v", clone.ID, h)
	}
	if h := r.open("w"); h.ID != w.ID {
		t.Errorf("the worktree of a clone that moved: expected %s, got %+v", w.ID, h)
	}
	if h, err := change.Open(r.at("w2")); err == nil || !strings.Contains(err.Error(), "a copy of a worktree") {
		t.Errorf("a copy of a worktree, which has its git directory: expected it refused, got %v %+v", err, h)
	}
	copied := r.open("copy")
	if copied.ID != "" || copied.Name != "" {
		t.Errorf("a copy has the id and the name %+v", copied)
	}
	if err := copied.Keep("other"); err != nil || copied.ID == clone.ID || r.open("copy").ID != copied.ID {
		t.Errorf("a copy gets no id of its own: %v %+v", err, copied)
	}
}

// Gone is said only when each place that crate knows of was asked, and none has the folder.
func TestAFolderIsGoneWhenItIsInNoPlaceThatCrateKnows(t *testing.T) {
	for _, row := range []struct {
		name, folder, do string
		there, gone      bool
	}{
		{"in its place", "w", "true", true, false},
		{"deleted", "w", "rm -r w", false, true},
		{"its clone deleted too", "w", "rm -r w clone", false, true},
		{"moved by git, and its clone not used since", "w", "git -C clone worktree move ../w w3", true, false},
		{"another change in its place", "w", "rm -r w; git -C clone worktree prune; git -C clone worktree add -q -b new ../w; printf 'bbbbbbbbbbbbbbbb\n%s\nname\n' $(stat -c %i clone/.git/worktrees/w) >clone/.git/worktrees/w/crate-id", false, true},
		{"a folder with no id in its place", "w", "rm -r w; mkdir w", true, false},
		{"a clone that moved, and was not used since", "clone", "mv clone moved", false, true},
		{"a parent that does not answer", "deep/w", "chmod 0 deep", false, false},
		{"git's folder does not answer", "w", "rm -r w; chmod 0 clone/.git/worktrees", false, false},
		{"git's note of it is no file", "w", "rm -r w; rm clone/.git/worktrees/w/gitdir; mkdir clone/.git/worktrees/w/gitdir", false, false},
		{"its note does not answer", "w", "rm -r w; chmod 0 state/crate/changes/*/folder", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRepo(t)
			r.sh("clone", "git worktree add -q -b deep ../deep/w")
			h := r.kept(row.folder)
			r.sh(".", row.do)
			f := change.Read(h.ID, "name", []string{h.Folder}, []string{h.Admin}, false)
			r.sh(".", "chmod -R u+rwX .")
			if (f.Folder != "") != row.there || f.Gone != row.gone {
				t.Errorf("expected there %v, gone %v, got %q, %v", row.there, row.gone, f.Folder, f.Gone)
			}
		})
	}
	// its things are labelled with the place it was made in, and it was used from another since
	r := newRepo(t)
	h := r.kept("clone")
	r.sh(".", "mv clone moved")
	r.kept("moved")
	if f := change.Read(h.ID, "name", []string{h.Folder}, []string{h.Admin}, false); f.Folder != r.at("moved") || f.Gone {
		t.Errorf("a clone used from its new place: got %q, gone %v", f.Folder, f.Gone)
	}
	if f := change.Read(h.ID, "name", nil, nil, false); f.Folder != r.at("moved") {
		t.Errorf("a clone with nothing that says its place but its note: got %q", f.Folder)
	}
}

// The week is one of looks that all found no folder: any use, a gap, or a clock that goes back begins it again.
func TestAWeekWithNoFolderIsAWeekOfLooks(t *testing.T) {
	const hour, day = time.Hour, 24 * time.Hour
	start := time.Now().Truncate(time.Second)
	daily := []time.Duration{0, day, 2 * day, 3 * day, 4 * day, 5 * day, 6 * day, 7 * day}
	for _, row := range []struct {
		name  string
		looks []time.Duration
		use   int // before the look of this number somebody used it
		ends  bool
	}{
		{"a look each day", daily, -1, true},
		{"two looks", []time.Duration{0, 8 * day}, -1, false},
		{"a gap of two days", []time.Duration{0, day, 2 * day, 4 * day, 5 * day, 6 * day, 7 * day}, -1, false},
		{"used within it", daily, 4, false},
		{"a clock that went back", []time.Duration{0, day, 2 * day, 3 * day, 4 * day, 5 * day, 6 * day, 5 * day, 6 * day, 7 * day}, -1, false},
		{"a week after the gap", append([]time.Duration{-3 * day}, daily...), -1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			const id = change.ID("aaaaaaaaaaaaaaaa")
			var last change.Action
			for i, at := range row.looks {
				if i == row.use {
					if err := change.Seen(id); err != nil {
						t.Fatal(err)
					}
				}
				f := change.Read(id, "name", []string{"/no/such/folder"}, nil, false)
				last = change.Decide(f, start.Add(at))
				held := hold(t, id, true)
				if err := held.Looked(last); err != nil {
					t.Fatal(err)
				}
				held.Release()
			}
			if (last.Do == change.Remove) != row.ends {
				t.Errorf("expected its end %v, got %s: %s", row.ends, last.Do, last.Why)
			}
		})
	}
}

// One who waits for the lock of a change that ends has a lock of nothing: it must take the new one, beside no other.
func TestALockIsOfTheFileThatIsThere(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const id = change.ID("aaaaaaaaaaaaaaaa")
	inside, turns := make(chan struct{}, 1), make(chan int)
	for range 6 {
		go func() {
			both := 0
			for range 500 {
				held, err := change.Hold(context.Background(), id, "name", true)
				if err != nil {
					t.Error(err)
					break
				}
				select {
				case inside <- struct{}{}:
					time.Sleep(50 * time.Microsecond)
					<-inside
				default:
					both++
				}
				_ = held.Forget()
				held.Release()
			}
			turns <- both
		}()
	}
	both := 0
	for range 6 {
		both += <-turns
	}
	if both > 0 {
		t.Errorf("two were alone at once, %d times", both)
	}
}
