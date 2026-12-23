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
)

// ID names one change for its whole life, whatever its folder is called.
type ID string

// Home is a change's folder, with the id and the name kept in its git directory. A folder that never had an up has neither.
type Home struct {
	ID     ID
	Name   string // of all it runs: worked out at its first up and kept, so a folder that moves keeps its data
	Folder string // the checkout's root
	Admin  string // the folder's own git directory, which stays the same one when the folder moves
	last   string // the folder it was last used from
}

// idFile holds the id, the folder it was last used from and the name, a line each. No commit holds it.
const idFile = "crate-id"

// Open reads the change of the checkout at root, and writes nothing. A folder copied with its git directory, or with a
// link to one, has the id of the folder it was copied from: it is refused while that one is there.
func Open(root string) (Home, error) {
	h, err := homeAt(root)
	if err != nil || h.ID == "" || h.last == root {
		return h, err
	}
	if other, err := homeAt(h.last); err != nil || other.ID == h.ID {
		return Home{}, errors.Join(err, fmt.Errorf("%s has the id of %s, as a copy of it has, so crate does nothing in it: make a worktree instead (git worktree add)", root, h.last))
	}
	return h, nil
}

// Keep keeps the name for the rest of the change's life, gives the change its id when it has none, and says that it is
// used from its folder now.
func (h *Home) Keep(name string) error {
	place := os.Rename
	if h.ID == "" {
		h.ID, place = ID(strings.ToLower(rand.Text()[:16])), os.Link
	}
	h.Name = name
	err := write(filepath.Join(h.Admin, idFile), fmt.Sprintf("%s\n%s\n%s\n", h.ID, h.Folder, name), place)
	if errors.Is(err, fs.ErrExist) { // a link is never put over another: another verb made the id first
		*h, err = Open(h.Folder)
	}
	return err
}

// homeAt reads the change at folder, whose .git is a git directory or a file that names one.
func homeAt(folder string) (Home, error) {
	h := Home{Folder: folder, Admin: filepath.Join(folder, ".git")}
	if data, err := os.ReadFile(h.Admin); err == nil {
		h.Admin = from(folder, strings.TrimPrefix(string(data), "gitdir: "))
	}
	data, err := os.ReadFile(filepath.Join(h.Admin, idFile))
	if missing(err) {
		return h, nil
	}
	lines := strings.Split(string(data), "\n")
	if err != nil || len(lines) != 4 || len(lines[0]) != 16 {
		return Home{}, errors.Join(err, fmt.Errorf("%s in %s holds no id, folder and name: %q", idFile, h.Admin, data))
	}
	h.ID, h.last, h.Name = ID(lines[0]), lines[1], lines[2]
	return h, nil
}

// from is the path that one of git's files names, which may be relative to base.
func from(base, path string) string {
	if path = strings.TrimSpace(path); filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, path)
}

func missing(err error) bool { return errors.Is(err, fs.ErrNotExist) }
