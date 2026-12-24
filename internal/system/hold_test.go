package system_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/machine/machinetest"
	"github.com/matta-kelly/crate/internal/system"
)

// fullMachine never has a place.
type fullMachine struct{ machinetest.Recorder }

func (m *fullMachine) Hold(ctx context.Context, _, _, _ string, _ func(string) bool) (func(), string, error) {
	<-ctx.Done()
	return nil, "", errors.New("full")
}

// A check waits for a place no longer than limit.Hold, and no longer than its own run, and then makes nothing.
func TestHoldIsBoundedByItsLimitAndItsRun(t *testing.T) {
	t.Setenv("CRATE_LIMIT_SCALE", "3600") // limit.Hold is an hour: a second
	stopped, stop := context.WithCancel(context.Background())
	stop()
	for name, ctx := range map[string]context.Context{"the limit": context.Background(), "a run that is stopped": stopped} {
		m := &fullMachine{}
		start := time.Now()
		err := system.New(m, system.Spec{Kind: system.Check, Name: "cratetest-full", Checkout: "/nonexistent"}).Hold(ctx)
		if err == nil || err.Error() != "full" || time.Since(start) > 4*time.Second || len(m.Calls) != 0 {
			t.Errorf("%s: %v after %v, and %v", name, err, time.Since(start), m.Calls)
		}
	}
}
