package gate

// A store that is busy has not said what an image is, and crate never acts on that: the ship does not start, and no
// kept image is removed. The stand-in podman answers `images` with the repo's kept images, never answers `image
// inspect` or `image exists` (it waits for the store's lock, as a podman does), and records each `image rm`.

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/limit"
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
	f.repo.DropKept(&out)
	if data, _ := os.ReadFile(removed); len(data) != 0 {
		t.Errorf("expected the kept image to stay, but these were removed:\n%s", data)
	}
}

// The image of the green main's inputs stays, published or not, as each check plays the app from it. One of other inputs goes,
// and with no green main nothing is known to be old.
func TestTheKeptImageOfTheGreenMainStays(t *testing.T) {
	f, removed := busyShipFixture(t)
	hash, err := devimage.InputsHash(f.repo.Bare, "main", declaration.App{Name: "web", Folder: "web", Publish: "x"}.Inputs())
	if err != nil {
		t.Fatal(err)
	}
	now, old := f.repo.keptApp("web", hash), f.repo.keptApp("web", "0123456789abcdef")
	stub := "#!/bin/sh\ncase \"$1 $2\" in\n\"images --filter\") echo " + now + "; echo " + old + " ;;\n" +
		"\"image rm\") echo \"$3\" >>" + removed + " ;;\n\"image inspect\") echo " + f.repo.main() + " ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(removed), "podman"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.repo.state("ship"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.appendState("ship", "published", "localhost:5000/o/web:1"); err != nil { // so there is nothing to publish
		t.Fatal(err)
	}
	publishing, _, err := f.repo.tryLock("ship/ship.lock")
	if err != nil {
		t.Fatal(err)
	}
	f.repo.DropKept(io.Discard)
	if data, _ := os.ReadFile(removed); len(data) != 0 {
		t.Errorf("beside a publish, these went:\n%s", data)
	}
	publishing()
	f.repo.DropKept(io.Discard)
	if data, _ := os.ReadFile(removed); string(data) != old+"\n" {
		t.Errorf("expected only %s to go, got\n%s", old, data)
	}
	f.git(f.repo.Bare, "update-ref", "-d", "refs/heads/main")
	_ = os.Remove(removed)
	f.repo.DropKept(io.Discard)
	if data, _ := os.ReadFile(removed); len(data) != 0 {
		t.Errorf("with no green main, these went:\n%s", data)
	}
}

// stoppedAfter plays a run: a limit of 3 s on its context, the asks of the run that waited for a store that did not answer
// (a stand-in that answers after wait, each ask passing at 1 s), and then the run's own work until the limit. It gives
// what the run says of its end.
func stoppedAfter(t *testing.T, wait time.Duration, lateAsk bool) error {
	t.Helper()
	t.Setenv("CRATE_LIMIT_SCALE", "3600") // the grace is 1 s
	ctx := process.EnsureBudget(context.Background(), time.Hour)
	limit := 3 * time.Second
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	began, spent0 := time.Now(), process.BudgetOf(ctx).Spent()
	if wait > 0 {
		busy := filepath.Join(t.TempDir(), "busy")
		if err := os.WriteFile(busy, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		go func() { time.Sleep(wait); _ = os.Remove(busy) }()
		call := process.Call{Prog: "sh", Args: []string{"-c", "while [ -e " + busy + " ]; do sleep 0.05; done"}, Limit: time.Second}
		if _, err := process.Await(ctx, call); err != nil {
			t.Fatalf("the store was to answer, got %v", err)
		}
	}
	if lateAsk { // an ask that is in flight at the limit, and has waited a moment
		time.Sleep(limit - 20*time.Millisecond - time.Since(began))
		_, _ = process.Await(ctx, process.Call{Prog: "sleep", Args: []string{"30"}, Limit: time.Second})
	}
	<-ctx.Done()
	own := time.Since(began) - (process.BudgetOf(ctx).Spent() - spent0)
	return stoppedBy(ctx, "check", limit, own, func(err error) error { return err })
}

// At the end of the change's own limit the change failed only if its own time, the time less what its asks waited for a store
// that did not answer, reached the limit. A run that waited two of its three seconds and then ran out of time is an error,
// whatever the store did after; one that ran all its time is a fail; and one with a moment's ask in flight at the limit is
// still a fail: a real run over does not hide as an error.
func TestAStoreThatTookTheChangesTimeIsAnErrorAndARunOverIsAFail(t *testing.T) {
	err := stoppedAfter(t, 2200*time.Millisecond, false)
	if fault.IsChange(err) || !errors.Is(err, process.ErrNotKnown) {
		t.Errorf("a store that answered late: expected an error that is not the change's, got %v (change %v)", err, fault.IsChange(err))
	}
	if err := stoppedAfter(t, 0, false); !fault.IsChange(err) {
		t.Errorf("a run that took all its own time: expected the change's fail, got %v", err)
	}
	if err := stoppedAfter(t, 0, true); !fault.IsChange(err) {
		t.Errorf("a run over with an ask in flight at the limit: expected the change's fail, got %v", err)
	}
}

// A stop that is not the limit is the caller's, and no one's fault.
func TestAStopThatIsNotTheLimitIsNoOnesFault(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := stoppedBy(ctx, "check", time.Second, 0, func(err error) error { return err }); !errors.Is(err, context.Canceled) || fault.IsChange(err) {
		t.Errorf("expected the context's own stop, got %v", err)
	}
}

// The builds after a check's run take the run's budget, not one of their own: with the budget spent, buildImages gives up
// after one ask, where a budget of its own would have been asked three times.
func TestTheBuildsAfterARunShareItsBudgetOfWaiting(t *testing.T) {
	f := newFixture(t, "name = \"repo\"\n\n[[images]]\npublish = \"localhost:5000/o/img\"\ncontainerfile = \"img/Containerfile\"\ninputs = [\"img\"]\n")
	base := f.git(f.client, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(f.client, "img"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write("img/Containerfile", "FROM scratch\n")
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", "the image")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte("#!/bin/sh\nexec sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CRATE_LIMIT_SCALE", "300") // an ask is 1 s, and a budget is 3 s

	ctx := busyBudget(context.Background())
	_, _ = process.Await(ctx, process.Call{Prog: "sleep", Args: []string{"30"}, Limit: 3 * time.Second}) // the run spent it all
	decl, err := declaration.Load(f.client)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = f.repo.buildImages(ctx, f.client, base, decl, f.repo.begin("check", "sys", "tip", nil), io.Discard)
	if !errors.Is(err, process.ErrNotKnown) {
		t.Fatalf("expected not known yet, got %v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("expected one ask of 1 s on the spent budget of the run, got %v", took)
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

// The slack is under limit.Podman, so every real wait of the store (an ask is unanswered only after limit.Podman) stays an
// error, and over an ordinary lookup (a podman call of 100 to 300 ms), so a true overrun whose limit lands during one stays
// a fail. Both edges: a run short of its limit by less than the slack is the change's, and by more is the machine's.
func TestTheSlackIsUnderOneAskAndOverOneOrdinaryLookup(t *testing.T) {
	slack := ownSlack()
	if slack <= 300*time.Millisecond && limit.Podman() >= 2*time.Second {
		t.Errorf("expected a slack over an ordinary lookup of 300 ms, got %v", slack)
	}
	if slack >= limit.Podman() {
		t.Errorf("expected a slack under one ask of %v, got %v", limit.Podman(), slack)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	<-ctx.Done()
	refuse := func(err error) error { return err }
	limitOf := 60 * time.Second
	if err := stoppedBy(ctx, "check", limitOf, limitOf-slack+50*time.Millisecond, refuse); !fault.IsChange(err) {
		t.Errorf("a run short of its limit by less than the slack: expected the change's fail, got %v", err)
	}
	if err := stoppedBy(ctx, "check", limitOf, limitOf-slack-50*time.Millisecond, refuse); fault.IsChange(err) || !errors.Is(err, process.ErrNotKnown) {
		t.Errorf("a run short of its limit by more than the slack: expected an error of the machine, got %v", err)
	}
}
