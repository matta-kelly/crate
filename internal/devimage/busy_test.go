package devimage_test

// A store that is busy is not a failure. A build's commit, an image's removal or a prune holds the store's lock, and a
// lookup waits for it as podman does. The lookup passes limit.Podman, and then the answer is "not known yet": the
// caller asks again, and records no error. The stand-in podman holds the lock while $T/lock is there.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/process"
)

// lock holds the stand-in store's lock until it is released.
func lock(t *testing.T) (release func()) {
	t.Helper()
	path := filepath.Join(os.Getenv("T"), "lock")
	must(t, os.WriteFile(path, nil, 0o644))
	return func() { _ = os.Remove(path) }
}

func asks(t *testing.T, calls string) int {
	t.Helper()
	n := 0
	for _, l := range strings.Split(read(t, calls), "\n") {
		if strings.HasPrefix(l, "podman image exists") {
			n++
		}
	}
	return n
}

func TestALookupOfABusyStoreAsksAgainAndGetsTheAnswer(t *testing.T) {
	_, calls := given(t)
	t.Setenv("CRATE_LIMIT_SCALE", "30") // an ask is 1 s, and a caller waits 30 s
	holds(t, "ghcr.io/matta-kelly/x-dev:0123456789abcdef")
	release := lock(t)
	go func() { time.Sleep(2500 * time.Millisecond); release() }()
	held, err := devimage.InStore(context.Background(), "ghcr.io/matta-kelly/x-dev:0123456789abcdef")
	if err != nil || !held {
		t.Fatalf("expected the answer yes once the lock went, got %v, %v", held, err)
	}
	if n := asks(t, calls); n < 3 {
		t.Errorf("expected the ask made again each second the store was busy, got %d asks", n)
	}
}

func TestAStoreThatStaysBusyIsNotKnownYetAndNeverAFailure(t *testing.T) {
	_, calls := given(t)
	t.Setenv("CRATE_LIMIT_SCALE", "900") // an ask is 1 s, and a caller waits 1 s
	release := lock(t)
	defer release()
	_, err := devimage.InStore(context.Background(), "ghcr.io/matta-kelly/x-dev:0123456789abcdef")
	if !errors.Is(err, process.ErrNotKnown) {
		t.Fatalf("expected not known yet, got %v", err)
	}
	if process.ExitCode(err) == 1 {
		t.Errorf("expected no exit code 1, which means no: %v", err)
	}
	if asks(t, calls) < 1 {
		t.Errorf("expected the store asked")
	}
}

// A caller that cannot wait asks once: the answer is not known yet, and it leaves the work for its next start.
func TestACallerThatCannotWaitAsksOnce(t *testing.T) {
	_, calls := given(t)
	t.Setenv("CRATE_LIMIT_SCALE", "30")
	release := lock(t)
	defer release()
	start := time.Now()
	_, err := devimage.InStore(process.Once(context.Background()), "ghcr.io/matta-kelly/x-dev:0123456789abcdef")
	if !errors.Is(err, process.ErrNotKnown) {
		t.Fatalf("expected not known yet, got %v", err)
	}
	if n := asks(t, calls); n != 1 || time.Since(start) > 5*time.Second {
		t.Errorf("expected one ask of 1 s, got %d asks in %v", n, time.Since(start))
	}
}

// A real failure of the store stays an error, with podman's own message.
func TestAStoreThatFailsIsAnErrorAndNotUnknown(t *testing.T) {
	given(t)
	t.Setenv("EXISTS_ERR", "Error: cannot open the store")
	_, err := devimage.InStore(context.Background(), "ghcr.io/matta-kelly/x-dev:0123456789abcdef")
	if err == nil || errors.Is(err, process.ErrNotKnown) || !strings.Contains(err.Error(), "cannot open the store") {
		t.Errorf("expected podman's own error, got %v", err)
	}
}

// A caller has one budget of waiting for a busy store, whatever the number of its asks: a Local that finds the store
// busy for good is not known yet after the budget, about 3 s here, and not after a budget for each of its asks.
func TestABusyStoreCannotHoldALocalPastItsOneBudget(t *testing.T) {
	root, calls := given(t)
	t.Setenv("CRATE_LIMIT_SCALE", "300") // an ask is 1 s, and the budget is 3 s
	release := lock(t)
	defer release()
	start := time.Now()
	_, _, err := devimage.Local(context.Background(), devimage.Options{Root: root, Stderr: &bytes.Buffer{}}, "")
	took := time.Since(start)
	if !errors.Is(err, process.ErrNotKnown) {
		t.Fatalf("expected not known yet, got %v", err)
	}
	if took < 2*time.Second || took > 8*time.Second {
		t.Errorf("expected the wait of one budget, about 3 s, got %v", took)
	}
	if n := asks(t, calls); n < 2 || n > 5 {
		t.Errorf("expected a few asks within the budget, got %d", n)
	}
}

// The end of the check's context stops the Local that waits for the store, well before its budget.
func TestTheEndOfTheChecksContextStopsALocalThatWaitsForTheStore(t *testing.T) {
	root, _ := given(t)
	t.Setenv("CRATE_LIMIT_SCALE", "30") // an ask is 1 s, and the budget is 30 s
	release := lock(t)
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := devimage.Local(ctx, devimage.Options{Root: root, Stderr: &bytes.Buffer{}}, "")
	if err == nil || time.Since(start) > 6*time.Second {
		t.Errorf("expected the end of the context to stop it within seconds, got %v after %v", err, time.Since(start))
	}
}

// The clean-up of the older images asks the store once: a store that is busy for their removal leaves them for the next
// run, holds the Local no longer than one ask, and the ledger keeps them.
func TestTheCleanUpOfOlderImagesAsksOnceAndLeavesWhatTheStoreHasNotAnswered(t *testing.T) {
	root, calls := given(t)
	o := devimage.Options{Root: root, Stderr: &bytes.Buffer{}}
	image, _, err := devimage.Of(o)
	must(t, err)
	old := image + ":0123456789abcdef"
	ledger := filepath.Join(os.Getenv("XDG_STATE_HOME"), "crate", "dev-images")
	must(t, os.MkdirAll(filepath.Dir(ledger), 0o755))
	must(t, os.WriteFile(ledger, []byte(old+"\n"), 0o644))
	holds(t, old)
	must(t, os.WriteFile(filepath.Join(os.Getenv("T"), "lockrm"), nil, 0o644))
	t.Setenv("LOCKRM", old)             // only the removal of the older image waits for the store
	t.Setenv("CRATE_LIMIT_SCALE", "30") // an ask is 1 s
	start := time.Now()
	if _, _, err := devimage.Local(context.Background(), o, ""); err != nil {
		t.Fatalf("expected the Local to go on, got %v", err)
	}
	if took := time.Since(start); took > 6*time.Second {
		t.Errorf("expected one ask of the removal, got %v", took)
	}
	if n := strings.Count(read(t, calls), "podman image rm "+old+"\n"); n != 1 {
		t.Errorf("expected the removal asked once, got %d\n%s", n, read(t, calls))
	}
	if !strings.Contains(read(t, ledger), old) {
		t.Errorf("expected the ledger to keep %s, got %q", old, read(t, ledger))
	}
}
