package change

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
)

// Find is whether the repo's worktree list has the id, and the folder that holds it. The list is git's own record: the
// main checkout and each entry of worktrees/, which stays when a folder is moved or removed by hand, until git prunes it.
// A repo that is not there, or is no git directory, answers nothing: the id may live on where the repo went.
func Find(repo string, id ID) (listed Fact[bool], folder Fact[string]) {
	cannot := func(err error) (Fact[bool], Fact[string]) { return Unknown[bool](err), Unknown[string](err) }
	if _, err := os.Stat(filepath.Join(repo, "HEAD")); err != nil {
		return cannot(err)
	}
	admins := []string{repo}
	entries, err := os.ReadDir(filepath.Join(repo, "worktrees"))
	if err != nil && !missing(err) {
		return cannot(err)
	}
	for _, e := range entries {
		admins = append(admins, filepath.Join(repo, "worktrees", e.Name()))
	}
	for _, admin := range admins {
		got, last, err := readID(filepath.Join(admin, idFile))
		if missing(err) {
			continue
		}
		if err != nil {
			return cannot(err)
		}
		if got != id {
			continue
		}
		// where crate last used it, and where git last saw it: a move by git is known to git alone
		places := []string{last}
		if data, err := os.ReadFile(filepath.Join(admin, "gitdir")); err == nil {
			places = append(places, filepath.Dir(strings.TrimSpace(string(data))))
		} else if !missing(err) {
			return Known(true), Unknown[string](err)
		}
		for _, place := range places {
			there, err := holds(place, id)
			if err != nil {
				return Known(true), Unknown[string](err)
			}
			if there {
				return Known(true), Known(place)
			}
		}
		return Known(true), Gone[string]()
	}
	return Gone[bool](), Gone[string]()
}

// underWay is each file of a worktree's git directory that says git is in the middle of something, or keeps an edit.
var underWay = map[string]string{
	"rebase-merge":     "a rebase under way",
	"rebase-apply":     "a rebase or am under way",
	"MERGE_HEAD":       "a merge under way",
	"MERGE_AUTOSTASH":  "an autostash",
	"CHERRY_PICK_HEAD": "a cherry-pick under way",
	"REVERT_HEAD":      "a revert under way",
	"BISECT_LOG":       "a bisect under way",
}

// Left is what the folder holds that no commit does: changed, staged and untracked files, ignored files outside the
// disposable folders, edits that git was told not to see, and a step of git's own that is under way.
func (h Home) Left(disposable []string) Fact[[]string] {
	var left []string
	for name, what := range underWay {
		if _, err := os.Lstat(filepath.Join(h.Admin, name)); err == nil {
			left = append(left, what)
		} else if !missing(err) {
			return Unknown[[]string](err)
		}
	}
	status, err := git(h.Folder, "status", "--porcelain", "-z", "--branch", "--untracked-files=all", "--ignored=matching")
	if err != nil {
		return Unknown[[]string](err)
	}
	// the branch's line is always there, so no text at all is no answer
	lines := strings.Split(status, "\x00")
	if !strings.HasPrefix(lines[0], "## ") {
		return Unknown[[]string](errors.New("git status gave no answer"))
	}
	for _, line := range lines[1:] {
		if line == "" {
			continue
		}
		if path, ignored := strings.CutPrefix(line, "!! "); ignored {
			if !within(disposable, path) {
				left = append(left, "the ignored "+path)
			}
			continue
		}
		left = append(left, strings.TrimSpace(line))
	}
	flags, err := git(h.Folder, "ls-files", "-v", "-z")
	if err != nil {
		return Unknown[[]string](err)
	}
	for _, line := range strings.Split(flags, "\x00") {
		if len(line) < 3 || (line[0] != 'S' && line[0] != 's' && line[0] != 'h') {
			continue
		}
		path := line[2:]
		if _, err := os.Lstat(filepath.Join(h.Folder, path)); missing(err) {
			continue // a sparse checkout's
		}
		index, err := git(h.Folder, "rev-parse", ":"+path)
		if err != nil {
			return Unknown[[]string](err)
		}
		if now, err := git(h.Folder, "hash-object", "--", path); err != nil {
			return Unknown[[]string](err)
		} else if now != index {
			left = append(left, "an edit hidden from git status: "+path)
		}
	}
	return Known(left)
}

func within(folders []string, path string) bool {
	for _, f := range folders {
		f = strings.Trim(f, "/")
		if p := strings.TrimSuffix(path, "/"); p == f || strings.HasPrefix(p, f+"/") {
			return true
		}
	}
	return false
}

// git is git's stdout in dir, its last newline taken away. It takes no lock that another git waits for.
func git(dir string, args ...string) (string, error) {
	out, err := process.Output(context.Background(), process.Call{Name: "git " + args[0], Prog: "git",
		Args: append([]string{"--no-optional-locks", "-C", dir}, args...), Limit: limit.Git()})
	if err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	return out, nil
}
