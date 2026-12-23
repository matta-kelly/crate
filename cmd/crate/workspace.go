package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/member"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

// workspace is one checkout's running copy of its repo: its folder, its repo's name, and its own.
type workspace struct {
	root       string
	repo       string
	name       string
	disposable []string // the folders [tools] volumes names: what is in them can be made again
}

// openWorkspace reads the checkout that holds the caller's folder and settles its name.
func openWorkspace() (*workspace, error) {
	root, err := devimage.Toplevel(".")
	if err != nil {
		return nil, err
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
	name := system.Name(declared, filepath.Base(root))
	if err := system.CheckName(name); err != nil {
		return nil, err
	}
	disposable, err := decl.Tools.Folders()
	if err != nil {
		return nil, err
	}
	if len(disposable) == 0 {
		disposable = []string{member.DefaultFolder}
	}
	return &workspace{root: root, repo: declared, name: name, disposable: disposable}, nil
}

// head is the commit the checkout is at; "" when it has none.
func (w *workspace) head() string {
	out, err := exec.Command("git", "-C", w.root, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// system is this workspace as a system of one kind, on the default machine, its steps on rec (nil for none), and pass
// the names its dev server takes from crate's own env (up -e). A person's workspace gets the machine's router for its
// app's routes.
func (w *workspace) system(kind string, out io.Writer, rec *record.Run, pass []string) *system.System {
	spec := system.Spec{Kind: kind, Name: w.name, Checkout: w.root, Out: out, Record: rec, Pass: pass, Mounts: gitMounts(w.root)}
	if kind == system.Work {
		spec.Router = router.New(machine.Default())
	}
	return system.New(machine.Default(), spec)
}

// level brings the workspace level with its folder, and gives it with its change still held.
func (w *workspace) level(ctx context.Context, out io.Writer, rec *record.Run) (*system.System, *change.Held, error) {
	home, err := change.Open(w.root)
	if err != nil {
		return nil, nil, err
	}
	held, err := change.Hold(ctx, home.ID)
	if err != nil {
		return nil, nil, err
	}
	s := w.system(system.Work, out, rec, nil)
	s.Own(home)
	if err := s.Level(ctx, held); err != nil {
		held.Release()
		return nil, nil, err
	}
	return s, held, nil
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
