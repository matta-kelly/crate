package machine_test

// The order: each kind goes in a slice of its own under the machine's slice, with a weight that puts work
// first, a check next, postsubmit and attempt last. No level has a hard CPU or memory limit: crate's own line is a soft
// one, on its slice (bound_test.go).

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/machine"
)

var theFour = []string{machine.Work, machine.Check, machine.Postsubmit, machine.Attempt}

// Place gives <slice>-<kind>-<system>.slice under <slice>-<kind>.slice under <slice>.slice, each kind's
// slice with a weight in the contract's order, and no hard CPU or memory limit on either level.
func TestPlaceNamesEachSliceUnderItsKindAndTheMachinesSlice(t *testing.T) {
	f := newFixture(t, 1, 1, 1)
	weights := map[string]int{}
	for _, kind := range theFour {
		leaf := f.place(kind, "que-pasa-main")
		if want := f.slice + "-" + kind + `-que\x2dpasa\x2dmain.slice`; string(leaf) != want {
			t.Errorf("Place(%q, %q): expected %q, got %q", kind, "que-pasa-main", want, leaf)
		}
		kindSlice := f.slice + "-" + kind + ".slice"
		if got := f.show(string(leaf), "Slice")["Slice"]; got != kindSlice {
			t.Errorf("the %s leaf's slice: expected %q, got %q", kind, kindSlice, got)
		}
		if got := f.show(kindSlice, "Slice")["Slice"]; got != f.slice+".slice" {
			t.Errorf("the %s kind's slice: expected it under %q, got %q", kind, f.slice+".slice", got)
		}
		weight, err := strconv.Atoi(f.show(kindSlice, "CPUWeight")["CPUWeight"])
		if err != nil || weight < 1 {
			t.Errorf("the %s kind's slice: expected a CPUWeight, got %q", kind, f.show(kindSlice, "CPUWeight")["CPUWeight"])
		}
		weights[kind] = weight
		for _, unit := range []string{f.slice + ".slice", kindSlice} {
			props := f.show(unit, "AllowedCPUs", "MemoryMax", "MemorySwapMax", "CPUQuotaPerSecUSec")
			for key, value := range props {
				if !noLimit(value) {
					t.Errorf("%s: expected no hard %s of crate's, got %q", unit, key, value)
				}
			}
		}
	}
	if !(weights[machine.Work] > weights[machine.Check]) {
		t.Errorf("the weights: expected work above check, got work %d, check %d", weights[machine.Work], weights[machine.Check])
	}
	if !(weights[machine.Check] > weights[machine.Postsubmit]) {
		t.Errorf("the weights: expected check above postsubmit, got check %d, postsubmit %d", weights[machine.Check], weights[machine.Postsubmit])
	}
	if !(weights[machine.Check] > weights[machine.Attempt]) {
		t.Errorf("the weights: expected check above attempt, got check %d, attempt %d", weights[machine.Check], weights[machine.Attempt])
	}
}

// StopSlice stops the system's own slice, so a removed system leaves none; its kind's slice stays, and a second
// StopSlice, of a slice already gone, is no error.
func TestStopSliceStopsTheSystemsSliceAndKeepsItsKinds(t *testing.T) {
	f := newFixture(t, 1, 1, 1)
	leaf := string(f.place(machine.Work, "que-pasa-main"))
	kindSlice := f.slice + "-" + machine.Work + ".slice"
	for i := 0; i < 2; i++ {
		h := f.startHelper("unplace", machine.Work, "que-pasa-main")
		if out := strings.TrimSpace(h.waitOut(t, 30*time.Second)); out != "ok" {
			t.Fatalf("StopSlice %d: expected ok, got %q", i+1, out)
		}
		h.waitExit(t, 30*time.Second)
	}
	if got := f.show(leaf, "ActiveState")["ActiveState"]; got == "active" {
		t.Errorf("the leaf %s after StopSlice: expected it stopped, got %s", leaf, got)
	}
	if got := f.show(kindSlice, "ActiveState")["ActiveState"]; got != "active" {
		t.Errorf("the kind's slice %s after StopSlice: expected it kept, got %s", kindSlice, got)
	}
}

// noLimit is what systemd shows for a property crate does not set.
func noLimit(value string) bool {
	switch value {
	case "", "[not set]", "infinity", "max":
		return true
	}
	return false
}

// Four containers, one of each kind: each runs in its kind's slice, and the kernel holds that slice's cpu.weight, which
// is what divides the CPUs among the kinds when they all want them, in the order work, check, then postsubmit and attempt.
// The kernel's weights and the chain of cgroups to each container are read, not the CPU time the kinds got in a window:
// that time depends on the load of the whole host, and the weights are what the kernel shares by. Each level from the
// kind's slice down to the container has no quota (cpu.max), so a weight is the only thing that holds a kind back.
func TestTheKindsShareTheCPUsInOrder(t *testing.T) {
	f := newFixture(t, 4, 4, 4)
	names := map[string]string{}
	leaves := map[string]machine.Placement{}
	for _, kind := range theFour {
		name, leaf := f.start(kind, f.plainSystem(kind), nil, []string{"sleep", "infinity"})
		names[kind], leaves[kind] = name, leaf
	}
	deadline := time.Now().Add(30 * time.Second)
	for _, kind := range theFour {
		for !f.running(names[kind]) {
			if time.Now().After(deadline) {
				t.Fatalf("the %s container: expected it to run, got stopped", kind)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	weights := map[string]int{}
	for _, kind := range theFour {
		container := f.cgroup(names[kind])
		if !strings.Contains(container, "/"+string(leaves[kind])+"/") {
			t.Errorf("the %s container's cgroup: expected it under %q, got %q", kind, leaves[kind], container)
		}
		kindSlice := f.slice + "-" + kind + ".slice"
		at := strings.Index(container, "/"+kindSlice+"/")
		if at < 0 {
			t.Fatalf("the %s container's cgroup %q: expected it under its kind's slice %q", kind, container, kindSlice)
		}
		dir := container[:at+len("/"+kindSlice)]
		weight, err := strconv.Atoi(strings.TrimSpace(readFile(t, dir+"/cpu.weight")))
		if err != nil {
			t.Fatalf("the kernel's cpu.weight of %s: %v", dir, err)
		}
		weights[kind] = weight
		if want := machine.CPUWeight(kind); weight != want {
			t.Errorf("the %s kind's slice: expected the kernel to hold crate's weight %d, got %d", kind, want, weight)
		}
		// no quota from the kind's slice down to the container
		for path := container; strings.HasPrefix(path, dir); path = filepath.Dir(path) {
			if quota, err := os.ReadFile(filepath.Join(path, "cpu.max")); err == nil && !strings.HasPrefix(strings.TrimSpace(string(quota)), "max") {
				t.Errorf("%s: expected no CPU quota, got %q", path, quota)
			}
		}
	}
	if !(weights[machine.Work] > weights[machine.Check]) {
		t.Errorf("work and check: expected work's kernel weight greater, got work %d, check %d", weights[machine.Work], weights[machine.Check])
	}
	if !(weights[machine.Check] > weights[machine.Postsubmit]) {
		t.Errorf("check and postsubmit: expected check's kernel weight greater, got check %d, postsubmit %d", weights[machine.Check], weights[machine.Postsubmit])
	}
	if !(weights[machine.Check] > weights[machine.Attempt]) {
		t.Errorf("check and attempt: expected check's kernel weight greater, got check %d, attempt %d", weights[machine.Check], weights[machine.Attempt])
	}
}
