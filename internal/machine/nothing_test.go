package machine_test

// Where crate places nothing: behind a remote engine, whose work runs on another machine, it places nothing, and
// no count applies. A machine with no file is not one.

import (
	"path/filepath"
	"testing"

	"github.com/matta-kelly/crate/internal/machine"
)

// With CONTAINER_HOST, the engine is remote: crate places nothing, and nobody waits for a place.
func TestWithARemoteEngineNothingIsPlacedOrHeld(t *testing.T) {
	places(t, "1", "1", "1")
	t.Setenv("CONTAINER_HOST", "unix:///run/user/1000/podman/podman.sock")
	m := machine.Default()
	for _, system := range []string{"a", "b"} {
		if _, _, err := hold(m, machine.Check, system, true); err != nil {
			t.Errorf("%s: %v", system, err)
		}
	}
	if p, err := m.Place(machine.Work, "a"); err != nil || p != "" {
		t.Errorf("Place: %q, %v", p, err)
	}
}

// With no machine file, crate still places its work under its own slice: an untuned machine is bounded too.
func TestWithNoMachineFileCratePlaces(t *testing.T) {
	f := newFixture(t, 1, 1, 1)
	missing := "CRATE_MACHINE=" + filepath.Join(t.TempDir(), "never.toml")
	leaf := f.place(machine.Attempt, "que-pasa-main", missing)
	if want := f.slice + "-" + machine.Attempt + `-que\x2dpasa\x2dmain.slice`; string(leaf) != want {
		t.Errorf("Place with no file: expected %q, got %q", want, leaf)
	}
}
