package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

// workspace is one checkout's running copy of its repo: its folder, which is its change, its repo's name and its own.
type workspace struct {
	root string
	repo string
	name string
}

// openWorkspace reads the checkout that holds the caller's folder and settles its name: the one its first up kept, else
// the one crate.toml and its folder give.
func openWorkspace() (*workspace, error) {
	root, err := devimage.Toplevel(".")
	if err != nil {
		return nil, err
	}
	if there, err := change.There(root); err != nil || !there || !utf8.ValidString(root) {
		return nil, errors.Join(err, fmt.Errorf("crate knows a workspace by its folder's path, and %q does not read back as it is", root))
	}
	data, err := os.ReadFile(filepath.Join(root, "crate.toml"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var decl declaration.Declaration
	if err == nil {
		if decl, err = declaration.Parse(data); err != nil {
			return nil, err
		}
	}
	declared := decl.Name
	if declared == "" {
		if declared, err = devimage.RepoName(root); err != nil {
			return nil, err
		}
	}
	name := cmp.Or(change.Note(root, change.NameNote), system.Name(declared, filepath.Base(root)))
	if err := system.CheckName(name); err != nil {
		return nil, err
	}
	return &workspace{root: root, repo: declared, name: name}, nil
}

// head is the commit the checkout is at; "" when it has none.
func (w *workspace) head() string {
	out, err := exec.Command("git", "-C", w.root, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// system is this workspace as a system on the default machine, of the spec's kind and with what else the verb gives it.
func (w *workspace) system(spec system.Spec) *system.System {
	spec.Name, spec.Checkout, spec.Mounts, spec.Router = w.name, w.root, gitMounts(w.root), router.New(machine.Default())
	return system.New(machine.Default(), spec)
}

// gitMounts is the checkout's git folder when it lies outside the checkout, read-only at the same path, as the queue's
// check mounts the bare repo: a linked worktree's .git is a file that points into the main clone's .git/worktrees, so
// without it git does nothing in the workspace. A main clone's .git is inside its checkout, and needs none.
func gitMounts(root string) []system.Mount {
	out, err := exec.Command("git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return nil
	}
	common := filepath.Clean(strings.TrimSpace(string(out)))
	if rel, err := filepath.Rel(root, common); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return nil
	}
	return []system.Mount{{Path: common}}
}
