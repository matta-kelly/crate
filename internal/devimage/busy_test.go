package devimage_test

// A store that is busy is not a failure. A build's commit, an image's removal or a prune holds the store's lock, and a
// lookup waits for it as podman does. The lookup passes limit.Podman, and then the answer is "not known yet": the
// caller asks again, and records no error. The stand-in podman holds the lock while $T/lock is there.

import (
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
