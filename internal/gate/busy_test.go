package gate

// A store that is busy has not said what an image is, and crate never acts on that: the ship does not start, and no
// kept image is removed. The stand-in podman answers `images` with the repo's kept images, never answers `image
// inspect` or `image exists` (it waits for the store's lock, as a podman does), and records each `image rm`.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/process"
)

const shipDecl = "name = \"repo\"\n\n[[apps]]\nname = \"web\"\nfolder = \"web\"\npublish = \"localhost:5000/o/web\"\n"

func busyShipFixture(t *testing.T, listed ...string) (f *fixture, removed string) {
	t.Helper()
	f = newFixture(t, shipDecl)
	if err := os.MkdirAll(filepath.Join(f.client, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write("web/Containerfile", "FROM scratch\n")
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", "the app")
	f.git(f.client, "push", "-q", f.repo.Bare, "main")
	bin := t.TempDir()
	removed = filepath.Join(bin, "removed")
	stub := "#!/bin/sh\ncase \"$1 $2\" in\n\"images --filter\") printf '%s\\n' " + strings.Join(listed, " ") + " ;;\n" +
		"\"image rm\") echo \"$3\" >>" + removed + " ;;\n" +
		"\"image inspect\"|\"image exists\") exec sleep 600 ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CRATE_LIMIT_SCALE", "900") // an ask is 1 s, and a budget of waiting is 1 s
	return f, removed
}

// A ship that finds the store busy starts nothing and says nothing: the next start asks again.
func TestAShipStartThatFindsTheStoreBusyStartsNothingAndRecordsNothing(t *testing.T) {
	f, _ := busyShipFixture(t)
	if err := f.repo.StartShip(); err != nil {
		t.Errorf("expected the start to leave the work for the next start, got %v", err)
	}
	if _, err := os.Stat(f.repo.state("log.jsonl")); err == nil {
		data, _ := os.ReadFile(f.repo.state("log.jsonl"))
		t.Errorf("expected no record of a busy store, got\n%s", data)
	}
	if _, err := os.Stat(f.repo.state("ship", "run.log")); err == nil {
		t.Errorf("expected no run of the ship to have started")
	}
	if _, _, err := f.repo.shipWork(process.Once(context.Background())); err == nil || !strings.Contains(err.Error(), "not known yet") {
		t.Errorf("expected the work to be not known yet, got %v", err)
	}
}

// A kept image the store has not said anything of is never removed: the clean-up of the kept images leaves it for the
// next run, whether its inspect or its removal was not known yet.
func TestAKeptImageTheStoreHasNotSaidAnythingOfIsNeverRemoved(t *testing.T) {
	f, removed := busyShipFixture(t)
	// the stand-in lists a kept image of this repo; the repo's name is the fixture's folder's
	listed := f.repo.keptApp("web", "0123456789abcdef")
	bin := filepath.Dir(removed)
	stub := "#!/bin/sh\ncase \"$1 $2\" in\n\"images --filter\") echo " + listed + " ;;\n" +
		"\"image rm\") echo \"$3\" >>" + removed + " ;;\n" +
		"\"image exists\") exit 1 ;;\n\"image inspect\") exec sleep 600 ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	f.repo.dropKept(&out)
	if data, _ := os.ReadFile(removed); len(data) != 0 {
		t.Errorf("expected the kept image to stay, but these were removed:\n%s", data)
	}
}

// The end of the change's own limit is the change's fault, but never when the step under way was waiting for a store that
// did not answer: that time is not the change's, and the run is an error, never a fail.
func TestAStoreThatDidNotAnswerIsNeverTheChangesFault(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	<-ctx.Done()
	refuse := func(err error) error { return err }
	waited := fmt.Errorf("podman network exists did not get its turn: %w (%w)", process.ErrNotKnown, context.DeadlineExceeded)

	if err := stoppedBy(ctx, waited, "check", 30*time.Second, refuse); fault.IsChange(err) || !errors.Is(err, process.ErrNotKnown) {
		t.Errorf("a wait for the store: expected an error that is not the change's, got %v (change %v)", err, fault.IsChange(err))
	}
	if err := stoppedBy(ctx, errors.New("setup was slow"), "check", 30*time.Second, refuse); !fault.IsChange(err) {
		t.Errorf("a step that was slow: expected the change's own limit, got %v", err)
	}
	if err := stoppedBy(ctx, nil, "check", 30*time.Second, refuse); !fault.IsChange(err) {
		t.Errorf("the run's own end: expected the change's own limit, got %v", err)
	}
}

// A run has one budget of waiting for a busy store: what the run takes at its top is the budget its image, its up and
// its images find in their context, and the one a stop's own context is given.
func TestARunTakesOneBudgetOfWaiting(t *testing.T) {
	top := busyBudget(context.Background())
	if process.BudgetOf(top) == nil {
		t.Fatal("expected a budget")
	}
	inner, cancel := context.WithTimeout(top, time.Hour)
	defer cancel()
	for name, ctx := range map[string]context.Context{
		"shipWork":      inner,
		"the run again": busyBudget(inner),
		"an image":      process.EnsureBudget(inner, time.Hour),
	} {
		if process.BudgetOf(ctx) != process.BudgetOf(top) {
			t.Errorf("%s: expected the run's budget, got another", name)
		}
	}
}
