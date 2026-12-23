package change

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ID names one change for its whole life, whatever its folder is called.
type ID string

// Home is a change's folder and its id.
type Home struct {
	ID     ID
	Folder string // the checkout's root
	Admin  string // its own git directory: a linked worktree's lies under Repo
	Repo   string // the git directory its worktrees share
}

// idFile holds the id and the folder it was last used from, a line each, in the folder's own git directory. So it goes
// with the worktree, moves with it, and no commit holds it.
const idFile = "crate-id"

var validID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// Open is the change of the checkout at root, its id made on the first call. A folder copied with its git directory, or
// with a link to one, has the id of the folder it was copied from: it is refused while that one is there.
func Open(root string) (Home, error) {
	dirs, err := git(root, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		return Home{}, err
	}
	admin, repo, ok := strings.Cut(dirs, "\n")
	if !ok {
		return Home{}, fmt.Errorf("git gave no git directory for %s: %q", root, dirs)
	}
	h := Home{Folder: root, Admin: filepath.Clean(admin), Repo: filepath.Clean(repo)}
	path := filepath.Join(h.Admin, idFile)
	id, folder, err := readID(path)
	if errors.Is(err, fs.ErrNotExist) {
		raw := make([]byte, 8)
		if _, err := rand.Read(raw); err != nil {
			return Home{}, err
		}
		h.ID = ID(hex.EncodeToString(raw))
		if err := writeID(path, h, os.Link); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return Open(root) // another verb made it first
			}
			return Home{}, err
		}
		return h, nil
	}
	if err != nil {
		return Home{}, err
	}
	h.ID = id
	if folder == root {
		return h, nil
	}
	there, err := holds(folder, id)
	if err != nil {
		return Home{}, fmt.Errorf("the id of %s is also %s's, and whether that folder is there is not known: %w", root, folder, err)
	}
	if there {
		return Home{}, fmt.Errorf("%s is a copy of %s and has its id, so crate does nothing in it: make a worktree instead (git worktree add)", root, folder)
	}
	return h, writeID(path, h, os.Rename)
}

func readID(path string) (ID, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	id, folder, _ := strings.Cut(strings.TrimSuffix(string(data), "\n"), "\n")
	if !validID.MatchString(id) || !filepath.IsAbs(folder) {
		return "", "", fmt.Errorf("%s holds no id and folder: %q", path, data)
	}
	return ID(id), folder, nil
}

// writeID puts the whole file in place at once, by a link (never over another) or a rename.
func writeID(path string, h Home, place func(from, to string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".crate-id-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = fmt.Fprintf(f, "%s\n%s\n", h.ID, h.Folder)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return place(f.Name(), path)
}

// holds says a checkout with this id is at folder: its .git is a git directory, or names one, that has the id.
func holds(folder string, id ID) (bool, error) {
	admin := filepath.Join(folder, ".git")
	info, err := os.Lstat(admin)
	if missing(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		data, err := os.ReadFile(admin)
		if err != nil {
			return false, err
		}
		dir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
		if !ok {
			return false, fmt.Errorf("%s names no git directory", admin)
		}
		if admin = dir; !filepath.IsAbs(admin) {
			admin = filepath.Join(folder, admin)
		}
	}
	got, _, err := readID(filepath.Join(admin, idFile))
	if missing(err) {
		return false, nil
	}
	return got == id, err
}

func missing(err error) bool { return errors.Is(err, fs.ErrNotExist) }
