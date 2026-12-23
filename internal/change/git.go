package change

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
)

// Find is where the change's folder is on the disk: one of folders, those its things were made for, or where a git
// directory of repos says that the worktree with its id is now. A folder that is there counts, whatever git says of it,
// unless it has another change's id. Gone is only for a disk that answered for each.
func Find(id ID, folders, repos []string) Fact[string] {
	for _, repo := range repos {
		admins, err := os.ReadDir(filepath.Join(repo, "worktrees"))
		if err != nil && !missing(err) {
			return Unknown[string](err)
		}
		for _, admin := range admins {
			admin := filepath.Join(repo, "worktrees", admin.Name())
			if kept, err := readID(admin); missing(err) || (err == nil && kept.ID != id) {
				continue
			} else if err != nil {
				return Unknown[string](err)
			}
			if data, err := os.ReadFile(filepath.Join(admin, "gitdir")); err == nil {
				folders = append(folders, filepath.Dir(strings.TrimSpace(string(data))))
			}
		}
	}
	for _, folder := range folders {
		if _, err := os.Stat(folder); missing(err) {
			continue
		} else if err != nil {
			return Unknown[string](err)
		}
		if other, err := idAt(folder); err == nil && other != "" && other != id {
			continue
		}
		return Known(folder)
	}
	return Gone[string]()
}

// Edited is the last edit of a file that git tracks in the folder. What an app writes beside them, its logs, is no edit.
func Edited(folder Fact[string]) Fact[time.Time] {
	dir, ok := folder.Get()
	if !ok {
		return Unknown[time.Time](errors.New("its folder is " + folder.String()))
	}
	files, err := git(dir, "ls-files", "-z")
	if err != nil {
		return Unknown[time.Time](err)
	}
	var last time.Time
	for _, file := range strings.Split(files, "\x00") {
		if info, err := os.Lstat(filepath.Join(dir, file)); err == nil && file != "" && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return Known(last)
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

// Left is what the folder holds that no commit does: changed, staged and untracked files, ignored files that are not
// disposable, edits that git was told not to see, and a step of git's own that is under way.
func (h Home) Left() Fact[[]string] {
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
			keep, err := h.keeps(path)
			if err != nil {
				return Unknown[[]string](err)
			}
			if keep != "" {
				left = append(left, "the ignored "+keep)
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

// keeps is what of an ignored path is not disposable, "" for nothing. The repo says what is by a .gitignore it has
// committed, but for an .env file and a repo of its own, wherever they lie in it.
func (h Home) keeps(path string) (string, error) {
	said, err := git(h.Folder, "-c", "core.quotePath=false", "check-ignore", "-v", "--", path)
	if err != nil {
		return "", err
	}
	source, _, _ := strings.Cut(said, ":")
	if filepath.Base(source) != ".gitignore" || filepath.IsAbs(source) {
		return path, nil
	}
	if committed, err := git(h.Folder, "ls-tree", "--name-only", "HEAD", "--", source); err != nil || committed == "" {
		return path, err
	}
	found := ""
	err = filepath.WalkDir(filepath.Join(h.Folder, path), func(p string, d fs.DirEntry, err error) error {
		if err == nil && (strings.HasPrefix(d.Name(), ".env") || d.Name() == ".git") {
			found, _ = filepath.Rel(h.Folder, p)
			return fs.SkipAll
		}
		return err
	})
	return found, err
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
