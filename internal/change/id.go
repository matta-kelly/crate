// Package change is what crate knows of one change, by its id: where its folder is, what in it is unsaved, who uses it
// now, and what may be done with what it runs. It reads git, the disk and its own small state, and nothing of podman.
package change

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/matta-kelly/crate/internal/state"
)

// ID names one change for its whole life, whatever its folder is called.
type ID string

// Home is a change's folder, with the id and the name kept in its git directory. A folder that never had an up has neither.
type Home struct {
	ID     ID
	Name   string // of all it runs: worked out at its first up and kept, so a folder that moves keeps its data
	Folder string // the checkout's root
	Admin  string // the folder's own git directory, which stays the same one when the folder moves
}

const idFile = "crate-id" // the id, the inode of the git directory it was made in and the name, a line each. No commit holds it

// Open reads the change of the checkout at folder, and writes nothing. A copy of a worktree has a link to the git directory
// of the first, so to git the two are one: the copy is refused for as long as the first is there.
func Open(folder string) (Home, error) {
	h, err := read(folder)
	last, _, _ := strings.Cut(Note(h.ID, folderNote), "\n")
	if err != nil || h.ID == "" || last == "" || last == folder {
		return h, err
	}
	if first, err := read(last); err != nil || first.ID == h.ID {
		return Home{}, errors.Join(err, fmt.Errorf("%s has the git directory of %s, as a copy of a worktree has, so crate does nothing in it: make a worktree instead (git worktree add)", folder, last))
	}
	return h, nil
}

// read reads the change at folder, whose .git is a git directory or a file that names one. An id is of the one git
// directory it was made in: a copy, which is another one, has none.
func read(folder string) (Home, error) {
	h := Home{Folder: folder, Admin: filepath.Join(folder, ".git")}
	if data, err := os.ReadFile(h.Admin); err == nil {
		h.Admin = from(folder, strings.TrimPrefix(string(data), "gitdir: "))
	}
	data, err := os.ReadFile(filepath.Join(h.Admin, idFile))
	if missing(err) {
		return h, nil
	}
	lines := strings.Split(string(data), "\n")
	made, err2 := inode(h.Admin)
	if err = errors.Join(err, err2); err != nil || len(lines) != 4 || len(lines[0]) != 16 {
		return Home{}, errors.Join(err, fmt.Errorf("%s in %s holds no id, inode and name: %q", idFile, h.Admin, data))
	}
	if lines[1] == made {
		h.ID, h.Name = ID(lines[0]), lines[2]
	}
	return h, nil
}

// Keep keeps the name for good, and makes the id when there is none.
func (h *Home) Keep(name string) error {
	file := filepath.Join(h.Admin, idFile)
	unlock, err := state.Lock(file+".lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	now, err := read(h.Folder)
	made, err2 := inode(h.Admin)
	if err = errors.Join(err, err2); err != nil {
		return err
	}
	if h.ID == "" && now.ID != "" { // another verb made it first
		*h = now
		return nil
	}
	if h.ID == "" {
		h.ID = ID(strings.ToLower(rand.Text()[:16]))
	}
	h.Name = name
	return state.Write(file, fmt.Appendf(nil, "%s\n%s\n%s\n", h.ID, made, name))
}

// inode is what the disk knows a folder by: the same after a move on that disk, another for each copy.
func inode(folder string) (string, error) {
	info, err := os.Stat(folder)
	if err != nil {
		return "", err
	}
	return fmt.Sprint(info.Sys().(*syscall.Stat_t).Ino), nil
}

// from is the path that one of git's files names, which may be relative to base.
func from(base, path string) string {
	if path = strings.TrimSpace(path); filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, path)
}

func missing(err error) bool { return errors.Is(err, fs.ErrNotExist) }
