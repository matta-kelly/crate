package change

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
)

// Read is what git, the disk and crate's own state say of the change now. folders are those its things were made for, and
// admins their git directories, which name the folder that a worktree was moved to.
func Read(id ID, folders, admins []string, running bool) Facts {
	f := Facts{ID: id, Running: running}
	f.Absent, _ = time.Parse(time.RFC3339, Note(id, "absent"))
	f.Folder, f.Gone = find(id, folders, admins)
	used, err := os.Stat(filepath.Join(dir(id), "lock"))
	if edited := edited(f.Folder); err == nil && !edited.IsZero() {
		f.Last = slices.MaxFunc([]time.Time{edited, used.ModTime()}, time.Time.Compare)
	}
	return f
}

// find asks the disk, not git, whether the change has a folder: git still lists one that was deleted, and forgets one that
// was moved by hand. A folder that is there counts, unless it holds another change's id.
func find(id ID, folders, admins []string) (folder string, gone bool) {
	for _, admin := range admins {
		data, err := os.ReadFile(filepath.Join(admin, "gitdir")) // a main clone has none
		if err == nil {
			folders = append(folders, filepath.Dir(from(admin, string(data))))
		} else if !missing(err) {
			return "", false
		}
	}
	for _, folder := range folders {
		if _, err := os.Stat(folder); folder == "" || err != nil && !missing(err) {
			return "", false
		} else if err == nil {
			if other, err := homeAt(folder); err != nil || other.ID == "" || other.ID == id {
				return folder, false
			}
		}
	}
	return "", len(folders) > 0 // with no folder to ask for, nothing says that it is gone
}

// edited is the last edit of a file that git tracks, zero when git does not say. What an app writes beside them is no edit.
func edited(folder string) (last time.Time) {
	files, _ := Git(folder, "ls-files", "-z")
	for _, file := range strings.FieldsFunc(files, func(r rune) bool { return r == 0 }) {
		if info, err := os.Lstat(filepath.Join(folder, file)); err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last
}

// Landed is the proof that the change landed whole: the server keeps refs/landed/<sent>, the folder is still at that
// commit, and nothing in it is unsaved. Else the error says what it holds. It reads each of these itself.
func (h Home) Landed(sent string) (Ended, error) {
	if _, err := Git(h.Folder, "ls-remote", "--exit-code", "server", "refs/landed/"+sent); err != nil || sent == "" {
		return Ended{}, errors.Join(fmt.Errorf("the server does not say that %.7s landed", sent), err)
	}
	if head, err := Git(h.Folder, "rev-parse", "HEAD"); err != nil || head != sent {
		return Ended{}, errors.Join(fmt.Errorf("it is at %.7s, and %.7s is what landed", head, sent), err)
	}
	if left, err := h.unsaved(); err != nil || len(left) > 0 {
		return Ended{}, errors.Join(fmt.Errorf("it holds %s", strings.Join(left, ", ")), err)
	}
	return Ended{h.ID}, nil
}

// unsaved is what the folder holds that no commit does. What a .gitignore of the repo names is no work, but for an .env
// file and a repo inside: one that only the person's own exclude file names is work, as nobody else knows of it.
func (h Home) unsaved() (left []string, err error) {
	// git is in the middle of something, or keeps an edit
	for _, name := range []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "MERGE_AUTOSTASH", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG"} {
		if exists(filepath.Join(h.Admin, name)) {
			left = append(left, "git's "+name)
		}
	}
	for i, args := range [][]string{
		{"status", "-z", "--porcelain", "--branch", "--untracked-files=no"},
		{"ls-files", "-z", "--others", "--exclude-per-directory=.gitignore"},
		{"ls-files", "-z", "--others", "--exclude-per-directory=.gitignore", "--ignored"},
		{"ls-files", "-z", "-v"},
	} {
		out, err := Git(h.Folder, args...)
		if err != nil || i == 0 && !strings.HasPrefix(out, "## ") { // the branch's line is always there: no text is no answer
			return nil, errors.Join(err, errors.New("whether anything is unsaved is not known"))
		}
		for _, line := range strings.Split(out, "\x00") {
			switch {
			case line == "" || strings.HasPrefix(line, "## "):
			case i == 2 && !strings.HasPrefix(filepath.Base(line), ".env") && !strings.HasSuffix(line, "/"): // no repo inside
			case i == 3 && !strings.ContainsRune("Ssh", rune(line[0])): // git was not told to look away from it
			case i == 3 && !exists(filepath.Join(h.Folder, line[2:])): // a sparse checkout leaves it out
			default:
				left = append(left, strings.TrimSpace(line))
			}
		}
	}
	return left, nil
}

// Git is git's stdout in folder. It takes no lock that another git waits for.
func Git(folder string, args ...string) (string, error) {
	return process.Output(context.Background(), process.Call{Name: folder + ": git " + args[0], Prog: "git",
		Args: append([]string{"--no-optional-locks", "-C", folder}, args...), Limit: limit.Git()})
}

// exists is false only when the disk says so.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !missing(err)
}
