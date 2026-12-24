// Package machinetest holds a Machine for tests: it records each call and places in the slice a test names.
package machinetest

import (
	"context"
	"sync"

	"github.com/matta-kelly/crate/internal/machine"
)

// Call is one call on a Recorder: Op is Hold, Release, Place or StopSlice.
type Call struct {
	Op     string
	Kind   string
	System string
}

// Recorder is a Machine that records each call in order and places in Slice ("" for none).
type Recorder struct {
	Slice string
	Left  string // the folder that Hold says was in the place before
	Calls []Call

	mu sync.Mutex
}

var _ machine.Machine = (*Recorder)(nil)

func (r *Recorder) record(op, kind, system string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Calls = append(r.Calls, Call{Op: op, Kind: kind, System: system})
}

func (r *Recorder) Hold(_ context.Context, kind, system, _ string, _ func(string) bool) (func(), string, error) {
	r.record("Hold", kind, system)
	return func() { r.record("Release", kind, system) }, r.Left, nil
}

func (r *Recorder) Place(kind, system string) (machine.Placement, error) {
	if err := machine.CheckKind(kind); err != nil {
		return "", err
	}
	r.record("Place", kind, system)
	return machine.Placement(r.Slice), nil
}

func (r *Recorder) StopSlice(kind, system string) error {
	if err := machine.CheckKind(kind); err != nil {
		return err
	}
	r.record("StopSlice", kind, system)
	return nil
}
