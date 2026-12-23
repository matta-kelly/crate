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

// Home is a change's folder and what is kept beside it: its id and the name of all it runs. A folder that never had an up
// has neither.
type Home struct {
	ID     ID
	Name   string // worked out once and kept, so a folder that moves keeps its data; "" until its first up
	Folder string // the checkout's root
	Admin  string // its own git directory: a linked worktree's lies under Repo
	Repo   string // the git directory its worktrees share
	last   string // the folder it was last used from
}

// idFile holds the id, the folder it was last used from and the name, a line each, in the folder's own git directory. So
// it moves with the worktree, and no commit holds it.
const idFile = "crate-id"

var validID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// Open reads the change of the checkout at root, and writes nothing. A folder copied with its git directory, or with a
// link to one, has the id of the folder it was copied from: it is refused while that one is there.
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
	kept, err := readID(h.Admin)
	if missing(err) {
		return h, nil
	}
	if err != nil {
		return Home{}, err
	}
	h.ID, h.Name, h.last = kept.ID, kept.Name, kept.last
	if h.last == root {
		return h, nil
	}
	there, err := idAt(h.last)
	if err != nil {
		return Home{}, fmt.Errorf("the id of %s is also %s's, and whether that folder is there is not known: %w", root, h.last, err)
	}
	if there == h.ID {
		return Home{}, fmt.Errorf("%s is a copy of %s and has its id, so crate does nothing in it: make a worktree instead (git worktree add)", root, h.last)
	}
	return h, nil
}

// Make gives the change its id when it has none, and says it is used from its folder now.
func (h *Home) Make() error {
	if h.ID != "" {
		if h.last == h.Folder {
			return nil
		}
		return h.write(os.Rename)
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	h.ID = ID(hex.EncodeToString(raw))
	err := h.write(os.Link)
	if errors.Is(err, fs.ErrExist) { // another verb made it first
		*h, err = Open(h.Folder)
	}
	return err
}

// Keep keeps the name for the rest of the change's life.
func (h *Home) Keep(name string) error {
	if h.Name != "" {
		return nil
	}
	h.Name = name
	return h.write(os.Rename)
}

func readID(admin string) (Home, error) {
	path := filepath.Join(admin, idFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return Home{}, err
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) < 3 || !validID.MatchString(lines[0]) || !filepath.IsAbs(lines[1]) {
		return Home{}, fmt.Errorf("%s holds no id, folder and name: %q", path, data)
	}
	return Home{ID: ID(lines[0]), last: lines[1], Name: lines[2]}, nil
}

// write puts the whole file in place at once, by a link (never over another) or a rename.
func (h *Home) write(place func(from, to string) error) error {
	f, err := os.CreateTemp(h.Admin, ".crate-id-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = fmt.Fprintf(f, "%s\n%s\n%s\n", h.ID, h.Folder, h.Name)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	h.last = h.Folder
	return place(f.Name(), filepath.Join(h.Admin, idFile))
}

// idAt is the id of the checkout at folder, "" for none: its .git is a git directory, or names one, that keeps it.
func idAt(folder string) (ID, error) {
	admin := filepath.Join(folder, ".git")
	info, err := os.Lstat(admin)
	if missing(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		data, err := os.ReadFile(admin)
		if err != nil {
			return "", err
		}
		if admin = strings.TrimPrefix(strings.TrimSpace(string(data)), "gitdir: "); !filepath.IsAbs(admin) {
			admin = filepath.Join(folder, admin)
		}
	}
	kept, err := readID(admin)
	if missing(err) {
		return "", nil
	}
	return kept.ID, err
}

func missing(err error) bool { return errors.Is(err, fs.ErrNotExist) }
