package change_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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
		{"any file in an ignored folder of settings", "mkdir -p build/.env.d; echo K=1 >build/.env.d/local", "build/.env.d/local"},
		{"a repo in an ignored folder", "git init -q build/r", "build/r"},
		{"a bare repo in an ignored folder", "mkdir build; git init -q --bare build/b", "build/b"},
		{"a worktree in an ignored folder", "git worktree add -q -b inner build/wt", "build/wt"},
		{"a commit that only its reflog holds", "git checkout -q --detach; echo x >>code; git commit -qam lost; git checkout -q w", ""}, // the repo gets it
		{"an edit hidden from git", "git update-index --assume-unchanged code; echo x >>code", "code"},
		{"another edit hidden from git", "git update-index --skip-worktree code; echo x >>code", "code"},
		{"a rebase under way", "mkdir $(git rev-parse --git-dir)/rebase-merge", "rebase-merge"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRepo(t)
			r.sh("w", row.do)
			proof, err := change.Landed(r.at("w"), r.sent, r.sent)
			if row.holds == "" && err != nil || row.holds != "" && (err == nil || !strings.Contains(err.Error(), row.holds)) {
				t.Errorf("expected it kept for %q, got %v", row.holds, err)
			}
			held := hold(t, r.at("w"), true)
			if (proof.Of(held) == nil) != (row.holds == "") {
				t.Errorf("its proof says %v", proof.Of(held))
			}
		})
	}
	t.Run("a main clone", func(t *testing.T) {
		r := newRepo(t)
		r.sh("clone", "git merge -q w")
		if _, err := change.Landed(r.at("clone"), r.sent, r.sent); err != change.MainClone {
			t.Errorf("expected it kept as a main clone, got %v", err)
		}
	})
	t.Run("a server that does not say it landed", func(t *testing.T) {
		r := newRepo(t)
		r.sh("w", "git push -q server :refs/landed/"+r.sent)
		if _, err := change.Landed(r.at("w"), r.sent, r.sent); err == nil {
			t.Error("expected it kept")
		}
	})
	t.Run("a landing before this one", func(t *testing.T) {
		r := newRepo(t)
		for _, as := range []string{"", r.sh("clone", "git rev-parse main")} {
			if _, err := change.Landed(r.at("w"), r.sent, as); err == nil {
				t.Errorf("the server says it landed as itself, and %q was taken", as)
			}
		}
	})
	t.Run("a copy of a worktree", func(t *testing.T) {
		r := newRepo(t)
		r.sh(".", "cp -a w copy")
		if _, err := change.Landed(r.at("copy"), r.sent, r.sent); err == nil || !strings.Contains(err.Error(), "git has this worktree at "+r.at("w")) {
			t.Errorf("the copy: expected it kept, got %v", err)
		}
		for _, link := range []string{"w", "copy"} { // git moves it from one to the other by itself
			r.sh(".", "echo $PWD/"+link+"/.git >clone/.git/worktrees/w/gitdir")
			for _, folder := range []string{"w", "copy"} {
				if _, err := change.Landed(r.at(folder), r.sent, r.sent); err == nil {
					t.Errorf("%s, with git's link at %s: expected it kept", folder, link)
				}
			}
		}
		r.sh(".", "rm -r w")
		if _, err := change.Landed(r.at("copy"), r.sent, r.sent); err != nil {
			t.Errorf("the one that is left, which git knows: %v", err)
		}
	})
	t.Run("a git that answers nothing", func(t *testing.T) {
		r := newRepo(t)
		git, _ := exec.LookPath("git")
		r.sh(".", "mkdir bin; printf '#!/bin/sh\\ncase \"$*\" in *\" status \"*) exit 0;; esac\\nexec "+git+" \"$@\"\\n' >bin/git; chmod +x bin/git")
		t.Setenv("PATH", r.at("bin")+":"+os.Getenv("PATH"))
		if _, err := change.Landed(r.at("w"), r.sent, r.sent); err == nil {
			t.Error("expected it kept")
		}
	})
}

// The folder goes with its branch. A commit that only it held, as an amend leaves one, is the repo's for 30 days, and with no
// such ref the folder stays.
func TestALandedFolderLeavesItsCommitsToTheRepo(t *testing.T) {
	refs := func(r *repo) string {
		return r.sh("clone", "git for-each-ref --format='%(refname) %(objectname)' refs/crate/")
	}
	ago := func(days int) string { return time.Now().AddDate(0, 0, -days).Format(time.DateOnly) }
	for name, lost := range map[string]string{
		"by its HEAD, and a branch of the server's": "git checkout -q --detach; echo x >>code; git commit -qam lost; git rev-parse HEAD; git update-ref refs/remotes/server/x HEAD; git checkout -q w",
		"by its HEAD":              "git checkout -q --detach; echo x >>code; git commit -qam lost; git rev-parse HEAD; git checkout -q w",
		"by its branch's log only": "was=$(git rev-parse HEAD); lost=$(git commit-tree -m lost -p w w^{tree}); echo $lost; cd ../clone; git update-ref refs/heads/w $lost; git update-ref refs/heads/w $was",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			commit := r.sh("w", lost)
			for _, days := range []int{29, 31} {
				r.sh("clone", "git update-ref refs/crate/left/"+ago(days)+"/x HEAD")
			}
			proof, err := change.Landed(r.at("w"), r.sent, r.sent)
			if err != nil {
				t.Fatal(err)
			}
			held := hold(t, r.at("w"), true)
			if err := held.RemoveFolder(proof); err != nil {
				t.Fatal(err)
			}
			if left := r.sh(".", "ls; git -C clone branch --format='%(refname:short)'"); left != "clone\nserver.git\nstate\nmain" {
				t.Errorf("expected the folder and its branch gone, got %q", left)
			}
			got := refs(r)
			if !strings.Contains(got, "left/"+ago(0)+"/"+commit+" "+commit) || !strings.Contains(got, ago(29)) || strings.Contains(got, ago(31)) {
				t.Errorf("expected %.7s of today and the one of 29 days, got\n%s", commit, got)
			}
		})
	}
	r := newRepo(t)
	r.sh("w", "git checkout -q --detach; echo x >>code; git commit -qam lost; git checkout -q w; git update-ref refs/crate HEAD") // so nothing goes below it
	proof, err := change.Landed(r.at("w"), r.sent, r.sent)
	if err != nil {
		t.Fatal(err)
	}
	held := hold(t, r.at("w"), true)
	if err := held.RemoveFolder(proof); err == nil {
		t.Error("the folder went, and its commit is nowhere")
	}
	if err := held.RemoveFolder(change.Asked(r.at("w"))); err == nil {
		t.Error("the folder went by an owner's word, and nothing says that it landed")
	}
	if got := r.sh("w", "git rev-parse w"); got != r.sent {
		t.Errorf("the folder that stays is at %s", got)
	}
}

// Nothing is halfway: a folder with read-only folders in it goes whole, and one that cannot go stays whole. A branch that has
// moved on since the last look stays.
func TestALandedFolderGoesWholeOrStaysWhole(t *testing.T) {
	for name, c := range map[string]struct {
		do, undo string
		goes     bool
		branch   string
	}{
		"read-only folders":       {"mkdir -p build/mod/v1 build/shut; echo x >build/mod/v1/f; chmod 555 build/mod/v1 build/mod; chmod 0 build/shut", "true", true, "main"},
		"no write beside it":      {"mkdir -p build/mod; echo x >build/mod/f; chmod 555 build/mod ..", "chmod 755 .. ../w/build/mod", false, "main\nw"},
		"a branch that has moved": {"git update-ref refs/heads/w $(git commit-tree -m later -p w w^{tree})", "true", true, "main\nw"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			proof, err := change.Landed(r.at("w"), r.sent, r.sent)
			if err != nil {
				t.Fatal(err)
			}
			held := hold(t, r.at("w"), true)
			count := "find ../w 2>/dev/null | wc -l"
			r.sh("w", c.do)
			was := r.sh("clone", count)
			err = held.RemoveFolder(proof)
			r.sh("clone", c.undo)
			if now := r.sh("clone", count); (err == nil) != c.goes || c.goes && now != "0" || !c.goes && now != was {
				t.Errorf("expected it gone %v, got %v, with %s of its %s files", c.goes, err, now, was)
			}
			if got := r.sh("clone", "git branch --format='%(refname:short)'"); got != c.branch {
				t.Errorf("expected the branches %q, got %q", c.branch, got)
			}
		})
	}
}

// Gone is said only when the disk says that nothing is at the change's path, and the folder above it is there.
func TestAFolderIsGoneOnlyWhenTheDiskSaysSo(t *testing.T) {
	for _, row := range []struct {
		name, do    string
		there, gone bool
	}{
		{"in its place", "true", true, false},
		{"another folder in its place", "rm -r deep/w; mkdir deep/w", true, false},
		{"deleted", "rm -r deep/w", false, true},
		{"moved", "mv deep/w w3", false, true},
		{"moved, with a link to it in its place", "mv deep/w w3; ln -s ../w3 deep/w", false, true},
		{"the folder above it is gone, as a disk that is not mounted", "mv deep away", false, false},
		{"the folder above it does not answer", "chmod 0 deep", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRepo(t)
			r.sh("clone", "git worktree add -q -b deep ../deep/w")
			r.sh(".", row.do)
			f := change.Read(r.at("deep/w"), "name", false)
			_, err := change.Left(r.at("deep/w"))
			r.sh(".", "chmod -R u+rwX .")
			if f.There != row.there || f.Gone != row.gone {
				t.Errorf("expected there %v, gone %v, got %v, %v", row.there, row.gone, f.There, f.Gone)
			}
			if left := row.gone || strings.Contains(row.do, "away"); (err == nil) != left {
				t.Errorf("an owner who says from outside that it ended: expected %v, got %v", left, err)
			}
		})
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
			id := filepath.Join(t.TempDir(), "gone")
			var last change.Action
			for i, at := range row.looks {
				if i == row.use {
					if err := change.Seen(id); err != nil {
						t.Fatal(err)
					}
				}
				f := change.Read(id, "name", false)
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

// One who waits for the lock of a change that ends waits for the same file as the next: it stays.
func TestALockIsOfOneFileForGood(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	first := hold(t, "/w/a", true)
	waits := make(chan *change.Held)
	go func() {
		held, _ := change.Hold(context.Background(), "/w/a", "name", true)
		waits <- held
	}()
	time.Sleep(60 * time.Millisecond) // it has the file open now
	if err := first.Forget(); err != nil {
		t.Fatal(err)
	}
	first.Release()
	second := <-waits
	defer second.Release()
	soon, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if third, err := change.Hold(soon, "/w/b", "name", true); err == nil {
		third.Release()
		t.Error("two are alone at once")
	}
}

// A new file that git does not ignore is an edit, as one that git tracks. What a rule ignores, an app may write by itself.
func TestANewFileIsAnEdit(t *testing.T) {
	r := newRepo(t)
	held, err := change.Hold(context.Background(), r.at("w"), "name", true)
	if err != nil {
		t.Fatal(err)
	}
	held.Release()
	last := func(do string) time.Time {
		t.Helper()
		r.sh("w", do+"; find . ../state -not -newermt 2020-01-01 -o -exec touch -h -d '2 days ago' {} +; "+do)
		return change.Read(r.at("w"), "name", true).Last
	}
	if quiet := last("mkdir -p build; echo x >build/out"); time.Since(quiet) < 47*time.Hour {
		t.Errorf("what a rule ignores counts as an edit, %v", quiet)
	}
	for _, edit := range []string{"echo x >code", "mkdir -p more; echo x >more/new"} {
		if edited := last(edit); time.Since(edited) > time.Hour {
			t.Errorf("%q does not count as an edit, %v", edit, edited)
		}
	}
}

// Work that goes on side by side under one note is done when all of it is: not when the first is, and not when one failed.
func TestANoteIsWrittenOnceAllItsWorkPassed(t *testing.T) {
	r := newRepo(t)
	held, err := change.Hold(context.Background(), r.at("w"), "name", true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	for _, fails := range []error{nil, errors.New("half made")} {
		slow, ended := make(chan bool), make(chan error)
		go func() {
			ended <- held.While("whole", "yes", func() error { slow <- true; <-slow; return nil })
		}()
		<-slow
		if err := held.While("whole", "yes", func() error { return fails }); !errors.Is(err, fails) {
			t.Error(err)
		}
		if got := change.Note(r.at("w"), "whole"); got != "" {
			t.Errorf("while other work goes on, the note says %q", got)
		}
		slow <- true
		if err := <-ended; err != nil {
			t.Error(err)
		}
		if got, want := change.Note(r.at("w"), "whole"), map[bool]string{true: "yes"}[fails == nil]; got != want {
			t.Errorf("after all the work, one of it with %v, expected %q, got %q", fails, want, got)
		}
	}
	if err := held.While("whole", "yes", func() error { return nil }); err != nil || change.Note(r.at("w"), "whole") != "yes" {
		t.Errorf("work after one that failed: %v", err)
	}
}

// Whether a name is in use is asked of its lock. The kernel's list of all locks may miss one while others come and go.
func TestAUserIsAlwaysSeen(t *testing.T) {
	r := newRepo(t)
	if held, err := change.Hold(context.Background(), r.at("w"), "name", true); err != nil {
		t.Fatal(err)
	} else {
		held.Release()
	}
	if users := change.Users("name"); len(users) > 0 {
		t.Errorf("nobody is in it, and it says %q", users)
	}
	user := exec.Command("flock", "-s", r.at("state/crate/changes/name.lock"), "-c", "echo in; read line")
	in, err1 := user.StdinPipe()
	out, err2 := user.StdoutPipe()
	if err := errors.Join(err1, err2, user.Start()); err != nil {
		t.Fatal(err)
	}
	_, _ = out.Read(make([]byte, 3))
	done := make(chan bool)
	for i := range 4 { // locks that come and go, on each processor
		go func() {
			file, _ := os.Create(r.at("churn" + string(rune('a'+i))))
			for {
				select {
				case <-done:
					file.Close()
					return
				default:
					_ = syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
					_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				}
			}
		}()
	}
	missed := 0
	for range 3000 {
		if len(change.Users("name")) == 0 {
			missed++
		}
	}
	close(done)
	in.Close()
	_ = user.Wait()
	if missed > 0 {
		t.Errorf("its user was missed %d times of 3000", missed)
	}
}
