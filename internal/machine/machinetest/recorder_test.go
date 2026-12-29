package machinetest_test

import (
	"reflect"
	"testing"

	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/machine/machinetest"
)

// A recorder with no slice gives none.
func TestARecorderGivesItsSliceAndListsTheCallsInOrder(t *testing.T) {
	r := &machinetest.Recorder{Slice: "crate-attempt-1.slice"}
	var m machine.Machine = r
	release, _, err := m.Hold(t.Context(), "attempt", "que-pasa-main", "/w", nil)
	if err != nil {
		t.Fatal(err)
	}
	placement, err := m.Place("attempt", "que-pasa-main")
	if err != nil || placement != "crate-attempt-1.slice" {
		t.Errorf("Place: expected the slice a test names, got %q, %v", placement, err)
	}
	release()
	if _, err := m.Place("work", "build"); err != nil {
		t.Fatalf("Place work: %v", err)
	}
	none := &machinetest.Recorder{}
	if p, err := none.Place("check", "s"); err != nil || p != "" {
		t.Errorf("a recorder with no slice: expected no placement and no error, got %q, %v", p, err)
	}
	want := []machinetest.Call{
		{Op: "Hold", Kind: "attempt", System: "que-pasa-main"},
		{Op: "Place", Kind: "attempt", System: "que-pasa-main"},
		{Op: "Release", Kind: "attempt", System: "que-pasa-main"},
		{Op: "Place", Kind: "work", System: "build"},
	}
	if !reflect.DeepEqual(r.Calls, want) {
		t.Errorf("the calls: expected\n%+v\ngot\n%+v", want, r.Calls)
	}
}

func TestARecorderRefusesAKindOutsideTheFour(t *testing.T) {
	r := &machinetest.Recorder{Slice: "x.slice"}
	if _, err := r.Place("bogus", "s"); err == nil {
		t.Error("Place: expected an error for a kind outside the three, got none")
	}
}
