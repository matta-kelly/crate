package main

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// A linked worktree's workspace gets the main clone's git folder, read-only at its own path, so git works in it; a main
// clone's gets none, as its .git is inside the checkout.
func TestAWorktreesWorkspaceGetsItsGitFolder(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "main")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", main},
		{"-C", main, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "one"},
		{"-C", main, "worktree", "add", "-q", "-b", "work", filepath.Join(dir, "wt")},
	} {
		if o, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, o)
		}
	}
	if m := gitMounts(main); len(m) != 0 {
		t.Errorf("a main clone: %v, want none", m)
	}
	m := gitMounts(filepath.Join(dir, "wt"))
	want, _ := filepath.EvalSymlinks(filepath.Join(main, ".git"))
	if len(m) != 1 {
		t.Fatalf("a worktree: %v, want its main clone's .git", m)
	}
	if got, _ := filepath.EvalSymlinks(m[0].Path); got != want {
		t.Errorf("a worktree: %q, want %q", got, want)
	}
}
