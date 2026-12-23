package system_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

// With no proof that the change held ended, a removal asks podman nothing, not even what there is.
func TestNothingIsRemovedWithoutAProof(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte("#!/bin/sh\necho \"$@\" >> "+calls+"\necho '[]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("XDG_STATE_HOME", dir)
	held, err := change.Hold(context.Background(), "aaaaaaaaaaaaaaaa", true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	routes := router.New(machine.Default())
	for name, proof := range map[string]change.Ended{"the zero proof": {}, "one of another change": change.Asked("bbbbbbbbbbbbbbbb")} {
		if err := system.Remove(context.Background(), held, proof, []string{"volume data"}, routes); err == nil {
			t.Errorf("%s: the removal passed", name)
		}
	}
	if asked, err := os.ReadFile(calls); err == nil {
		t.Errorf("podman was called:\n%s", asked)
	}
	// and the right one does ask it, so the check above can fail
	if err := system.Remove(context.Background(), held, change.Asked(held.ID), nil, routes); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(calls); err != nil {
		t.Error("a removal with its proof asked podman nothing")
	}
}
