package change

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
func Read(id ID, name string, folders, admins []string, running bool) Facts {
	f := Facts{ID: id, Running: running}
	first, last, _ := strings.Cut(Note(id, absentNote), " ")
	f.Absent, _ = time.Parse(time.RFC3339, first)
	f.Looked, _ = time.Parse(time.RFC3339, last)
	f.Folder, f.Gone = find(id, folders, admins)
	used, err := os.Stat(lockFile(name))
	if edited := edited(f.Folder); err == nil && !edited.IsZero() {
		f.Last = slices.MaxFunc([]time.Time{edited, used.ModTime()}, time.Time.Compare)
	}
	return f
}

// find asks the disk, not git, whether the change has a folder: git still lists one that was deleted, and forgets one that
// was moved by hand. It asks in each place crate knows: the folders given, the one the change was last used from, and the
// one git lists for each git directory. A folder that is there counts, unless it holds another change's id.
func find(id ID, folders, admins []string) (folder string, gone bool) {
	note, err := os.ReadFile(filepath.Join(dir(id), folderNote))
	if at := strings.Split(string(note), "\n"); err == nil && len(at) == 2 {
		folders, admins = append(folders, at[0]), append(admins, at[1])
	} else if !missing(err) {
		return "", false
	}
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
			if other, err := read(folder); err != nil || other.ID == "" || other.ID == id {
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

// unsaved is what the folder holds that would go with it: an edit, a file that no rule of its commit calls no work, a
// repo, and a commit that nothing else holds.
func (h Home) unsaved() (left []string, err error) {
	// git is in the middle of something, or keeps an edit
	for _, name := range []string{"rebase-merge", "rebase-apply", "sequencer", "MERGE_HEAD", "MERGE_AUTOSTASH", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG"} {
		if exists(filepath.Join(h.Admin, name)) {
			left = append(left, "git's "+name)
		}
	}
	status, err := Git(h.Folder, "status", "-z", "--porcelain", "--branch", "--untracked-files=no")
	if err != nil || !strings.HasPrefix(status, "## ") { // the branch's line is always there: no text is no answer
		return nil, errors.Join(err, errors.New("whether anything is unsaved is not known"))
	}
	for _, line := range parts(status)[1:] {
		left = append(left, strings.TrimSpace(line))
	}
	files, err1 := Git(h.Folder, "ls-files", "-z", "-v")
	tracked := map[string]bool{}
	for _, line := range parts(files) {
		if tracked[line[2:]] = true; strings.ContainsRune("Ssh", rune(line[0])) && exists(filepath.Join(h.Folder, line[2:])) {
			left = append(left, line) // git was told to look away from it. A sparse checkout leaves such a file out
		}
	}
	was, err2 := Git(h.Folder, "log", "-g", "--format=%H", "HEAD")
	lost, err3 := Git(h.Folder, slices.Concat([]string{"rev-list"}, strings.Fields(was), []string{"--not", "--branches", "--remotes", "HEAD"})...)
	for _, commit := range strings.Fields(lost) {
		left = append(left, fmt.Sprintf("the commit %.7s, which no branch holds", commit))
	}
	others, repos, err4 := h.others(tracked)
	if err := errors.Join(err1, err2, err3, err4); err != nil || len(others) == 0 {
		return append(left, repos...), err
	}
	// which rule ignores each of them: one of a file that git tracks is of the commit, as nothing tracked is changed
	rules, err := process.Output(context.Background(), process.Call{Name: h.Folder + ": git check-ignore", Prog: "git", Limit: limit.Git(),
		Args: []string{"-C", h.Folder, "check-ignore", "-z", "-v", "--stdin"}, Stdin: strings.NewReader(strings.Join(others, "\x00"))})
	if err != nil && process.ExitCode(err) != 1 { // 1 is that none is
		return nil, err
	}
	noWork := map[string]bool{}
	for rule := range slices.Chunk(parts(rules), 4) { // the file, the line, the pattern and what it matches
		if len(rule) == 4 && tracked[rule[0]] && !strings.HasPrefix(rule[2], "!") && !strings.Contains(filepath.Base(rule[3]), ".env") {
			noWork[rule[3]] = true
		}
	}
	return slices.Concat(left, repos, slices.DeleteFunc(others, func(file string) bool { return noWork[file] })), nil
}

// others are the files of the folder that git does not track, by the disk, and the repos inside, a bare one too.
func (h Home) others(tracked map[string]bool) (files, repos []string, err error) {
	err = filepath.WalkDir(h.Folder, func(path string, d fs.DirEntry, err error) error {
		name, _ := filepath.Rel(h.Folder, path)
		switch {
		case err != nil:
			return err
		case name == ".git" && d.IsDir():
			return fs.SkipDir
		case name == ".git" || tracked[name]:
		case d.Name() == ".git", d.IsDir() && name != "." && exists(filepath.Join(path, "HEAD")) && exists(filepath.Join(path, "objects")):
			repos = append(repos, "the repo at "+name)
			if d.IsDir() {
				return fs.SkipDir
			}
		case !d.IsDir():
			files = append(files, name)
		}
		return nil
	})
	return files, repos, err
}

// parts are those of a text that git ends with a NUL each.
func parts(text string) []string {
	if text = strings.TrimSuffix(text, "\x00"); text == "" {
		return nil
	}
	return strings.Split(text, "\x00")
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
