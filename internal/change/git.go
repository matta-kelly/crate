package change

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
)

// Read is what git, the disk and crate's own state say of the change now.
func Read(folder, name string, running bool) Facts {
	f := Facts{Folder: folder, Running: running}
	first, last, _ := strings.Cut(Note(folder, absentNote), " ")
	f.Absent, _ = time.Parse(time.RFC3339, first)
	f.Looked, _ = time.Parse(time.RFC3339, last)
	there, err := There(folder)
	if err == nil && !there {
		_, err = os.Stat(filepath.Dir(folder)) // with no parent, a disk may not be mounted
	}
	f.There, f.Gone = there, err == nil && !there
	used, err := os.Stat(lockFile(name))
	if edited := edited(folder); there && err == nil && !edited.IsZero() {
		f.Last = slices.MaxFunc([]time.Time{edited, used.ModTime()}, time.Time.Compare)
	}
	return f
}

// There says whether the folder is at its path. A link there to another place is not it: a change is at its real path.
func There(folder string) (bool, error) {
	real, err := filepath.EvalSymlinks(folder)
	if missing(err) {
		return false, nil
	}
	return err == nil && real == folder, err
}

// edited is the last edit of a file that git tracks or does not ignore, zero when git does not say. An app writes in what is
// ignored, and that is no edit.
func edited(folder string) (last time.Time) {
	files, _ := Git(folder, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	for _, file := range strings.FieldsFunc(files, func(r rune) bool { return r == 0 }) {
		if info, err := os.Lstat(filepath.Join(folder, file)); err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last
}

// Files is what the folder holds now at the paths, saved or not: each file that git tracks or does not ignore, with its mode
// and what is in it as git names that. So an edit changes it, and a commit of the same files does not. Git knows which files
// are as it has them, and only the others are read.
func Files(folder string, paths []string) (files map[string]string, err error) {
	ask := func(args ...string) []string {
		text, e := Git(folder, slices.Concat([]string{"--literal-pathspecs"}, args, []string{"-z", "--"}, paths)...)
		err = errors.Join(err, e)
		return parts(text)
	}
	files = map[string]string{}
	if len(paths) == 0 {
		return files, nil
	}
	for _, line := range ask("ls-files", "--stage") {
		what, path, _ := strings.Cut(line, "\t")
		files[path] = what[:max(0, strings.LastIndexByte(what, ' '))] // its last word is the stage of a merge
	}
	for _, path := range append(ask("diff-files", "--name-only"), ask("ls-files", "--others", "--exclude-standard")...) {
		what, e := onDisk(filepath.Join(folder, path))
		if delete(files, path); e == nil {
			files[path] = what
		} else if !missing(e) {
			err = errors.Join(err, e)
		}
	}
	return files, err
}

// onDisk is a file's mode and git's name for what is in it.
func onDisk(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || info.IsDir() { // a repo inside this one
		return "160000", err
	}
	mode, text := "100644", io.Reader(nil)
	size := info.Size()
	if info.Mode()&fs.ModeSymlink != 0 {
		to, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		mode, text, size = "120000", strings.NewReader(to), int64(len(to))
	} else {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		text = f
		if info.Mode()&0o100 != 0 {
			mode = "100755"
		}
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", size)
	_, err = io.Copy(h, text)
	return fmt.Sprintf("%s %x", mode, h.Sum(nil)), err
}

// MainClone is why a repo's main clone never goes: it holds the repo.
var MainClone = errors.New("it is the repo's main clone")

// Linked is the git directory of the worktree at folder. A main clone has none of its own (MainClone), and a copy of a
// worktree has the first one's: what is done to it from the copy is done to the first. After a day git moves its own link to
// whichever of the two it ran in last, so the folders beside this one are asked too.
func Linked(folder string) (admin string, err error) {
	dirs, err := Git(folder, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	admin, common, _ := strings.Cut(dirs, "\n")
	if err != nil || admin == common {
		return "", cmp.Or(err, MainClone)
	}
	link, err := os.ReadFile(filepath.Join(admin, "gitdir"))
	if err != nil {
		return "", err
	}
	at := strings.TrimSpace(string(link))
	if !filepath.IsAbs(at) {
		at = filepath.Join(admin, at)
	}
	if real, err := filepath.EvalSymlinks(at); err != nil || real != filepath.Join(folder, ".git") {
		return "", fmt.Errorf("git has this worktree at %s, not at %s: if it was moved here, run git worktree repair in it. If it is a copy, make a worktree instead (git worktree add)", filepath.Dir(at), folder)
	}
	own, err := os.ReadFile(filepath.Join(folder, ".git"))
	beside, err1 := os.ReadDir(filepath.Dir(folder))
	if err := errors.Join(err, err1); err != nil {
		return "", err
	}
	for _, d := range beside {
		other := filepath.Join(filepath.Dir(folder), d.Name())
		if theirs, _ := os.ReadFile(filepath.Join(other, ".git")); d.IsDir() && other != folder && bytes.Equal(own, theirs) {
			return "", fmt.Errorf("%s has the git directory of %s, as one is a copy of the other: make a worktree instead of the copy (git worktree add)", folder, other)
		}
	}
	return admin, nil
}

// Landed is the proof that the change landed whole: its folder is a linked worktree, the server keeps refs/landed/<sent> at
// as, which is the answer to this land and not to one before, the folder is still at that commit, and nothing in it is
// unsaved. Else the error says what it holds. It reads each of these itself, and changes nothing.
func Landed(folder, sent, as string) (Ended, error) {
	admin, err := Linked(folder)
	if err != nil {
		return Ended{}, err
	}
	if said, err := Git(folder, "ls-remote", "--exit-code", "server", "refs/landed/"+sent); err != nil || sent == "" || as == "" || !strings.HasPrefix(said, as+"\t") {
		return Ended{}, errors.Join(fmt.Errorf("the server does not say that %.7s landed as %.7s", sent, as), err)
	}
	if head, err := Git(folder, "rev-parse", "HEAD"); err != nil || head != sent {
		return Ended{}, errors.Join(fmt.Errorf("it is at %.7s, and %.7s is what landed", head, sent), err)
	}
	if holds, err := unsaved(folder, admin); err != nil || len(holds) > 0 {
		return Ended{}, errors.Join(fmt.Errorf("it holds %s", strings.Join(holds, ", ")), err)
	}
	// what an amend or a rebase left: HEAD's log of moves and its branch's go with the folder. One that a remote-tracking
	// branch holds is left too, as the next fetch may drop that
	was, err1 := Git(folder, "log", "-g", "--format=%H", "HEAD", "--")
	if branch, err := Git(folder, "symbolic-ref", "-q", "HEAD"); err == nil {
		more, err := Git(folder, "log", "-g", "--format=%H", branch, "--")
		was, err1 = was+"\n"+more, errors.Join(err1, err)
	}
	left, err2 := Git(folder, slices.Concat([]string{"rev-list"}, strings.Fields(was), []string{"--not", "--branches", "HEAD"})...)
	if err := errors.Join(err1, err2); err != nil {
		return Ended{}, err
	}
	return Ended{folder: folder, sent: sent, left: strings.Fields(left)}, nil
}

// leftRefs holds, for 30 days (git's own time for them), the commits that only a landed folder held, by the day it went.
const leftRefs = "refs/crate/left/"

// RemoveFolder removes the folder of a change that landed, and its branch, once the repo holds what only the folder held.
func (h *Held) RemoveFolder(proof Ended) error {
	if err := proof.Of(h); err != nil || proof.sent == "" {
		return errors.Join(err, errors.New("only a folder that landed goes"))
	}
	repo, err := Git(h.Folder, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	if err := openFolders(h.Folder); err != nil {
		return err
	}
	branch, _ := Git(h.Folder, "symbolic-ref", "-q", "--short", "HEAD")
	old, err := Git(repo, "for-each-ref", "--format=%(refname)", leftRefs)
	var edits strings.Builder
	for _, commit := range proof.left {
		fmt.Fprintf(&edits, "update %s%s/%s %s\n", leftRefs, time.Now().Format(time.DateOnly), commit, commit)
	}
	for _, ref := range strings.Fields(old) {
		if day, _, _ := strings.Cut(strings.TrimPrefix(ref, leftRefs), "/"); day < time.Now().AddDate(0, 0, -30).Format(time.DateOnly) {
			fmt.Fprintf(&edits, "delete %s\n", ref)
		}
	}
	if err == nil {
		_, err = gitIn(repo, edits.String(), limit.Git(), "update-ref", "--stdin")
	}
	if err == nil {
		_, err = gitIn(repo, "", limit.GitRemote(), "worktree", "remove", h.Folder) // it may be large
	}
	if err == nil {
		err = os.Chdir(repo) // the caller was in the folder most likely, and nothing runs in one that is gone
	}
	if err != nil {
		return err
	}
	if at, _ := Git(repo, "rev-parse", "refs/heads/"+branch); branch != "" && at == proof.sent {
		_, err = Git(repo, "branch", "-q", "-D", branch)
	}
	return err
}

// openFolders lets each folder inside be emptied, as a read-only one (Go's module cache has them) stops git halfway. When one
// cannot be, nothing has gone yet, so the folder goes whole or stays whole.
func openFolders(folder string) error {
	const change = 2 | 1 // to write in it, and to go into it
	if err := syscall.Access(filepath.Dir(folder), change); err != nil {
		return fmt.Errorf("%s: %w", filepath.Dir(folder), err)
	}
	return filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || syscall.Access(path, change) == nil {
			return err
		}
		return os.Chmod(path, 0o700)
	})
}

// unsaved is what the folder holds that would be lost with it: an edit, a file that no rule of its commit calls no work, and
// a repo. admin is its own git directory.
func unsaved(folder, admin string) (holds []string, err error) {
	// git is in the middle of something, or keeps an edit
	for _, name := range []string{"rebase-merge", "rebase-apply", "sequencer", "MERGE_HEAD", "MERGE_AUTOSTASH", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG"} {
		if exists(filepath.Join(admin, name)) {
			holds = append(holds, "git's "+name)
		}
	}
	status, err := Git(folder, "status", "-z", "--porcelain", "--branch", "--untracked-files=no")
	if err != nil || !strings.HasPrefix(status, "## ") { // the branch's line is always there: no text is no answer
		return nil, errors.Join(err, errors.New("whether anything is unsaved is not known"))
	}
	for _, line := range parts(status)[1:] {
		holds = append(holds, strings.TrimSpace(line))
	}
	files, err1 := Git(folder, "ls-files", "-z", "-v")
	tracked := map[string]bool{}
	for _, line := range parts(files) {
		if tracked[line[2:]] = true; strings.ContainsRune("Ssh", rune(line[0])) && exists(filepath.Join(folder, line[2:])) {
			holds = append(holds, line) // git was told to look away from it. A sparse checkout leaves such a file out
		}
	}
	others, repos, err2 := others(folder, tracked)
	if err := errors.Join(err1, err2); err != nil || len(others) == 0 {
		return append(holds, repos...), err
	}
	// which rule ignores each of them: one of a file that git tracks is of the commit, as nothing tracked is changed
	rules, err := gitIn(folder, strings.Join(others, "\x00"), limit.Git(), "check-ignore", "-z", "-v", "--stdin")
	if err != nil && process.ExitCode(err) != 1 { // 1 is that none is
		return nil, err
	}
	noWork := map[string]bool{}
	for rule := range slices.Chunk(parts(rules), 4) { // the file, the line, the pattern and what it matches
		if len(rule) == 4 && tracked[rule[0]] && !strings.HasPrefix(rule[2], "!") && !strings.Contains(rule[3], ".env") {
			noWork[rule[3]] = true
		}
	}
	return slices.Concat(holds, repos, slices.DeleteFunc(others, func(file string) bool { return noWork[file] })), nil
}

// others are the files of the folder that git does not track, by the disk, and the repos inside, a bare one too.
func others(folder string, tracked map[string]bool) (files, repos []string, err error) {
	err = filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		name, _ := filepath.Rel(folder, path)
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
	return gitIn(folder, "", limit.Git(), args...)
}

func gitIn(folder, stdin string, most time.Duration, args ...string) (string, error) {
	return process.Output(context.Background(), process.Call{Name: folder + ": git " + args[0], Prog: "git",
		Args: append([]string{"--no-optional-locks", "-C", folder}, args...), Stdin: strings.NewReader(stdin), Limit: most})
}

// exists is false only when the disk says so.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !missing(err)
}
