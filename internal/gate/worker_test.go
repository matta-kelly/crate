package gate

// The worker on real git with a stand-in check: a tree fails when it holds a file named red, a file named slow makes
// its check take a while, and a file named sick makes crate unable to check it (an error, not a fail) while the
// fixture's sick count lasts, or for ever when lonely is set. Each case is a path through the queue.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/record"
)

type fixture struct {
	t      *testing.T
	repo   *Repo
	client string
	out    bytes.Buffer

	running, most atomic.Int32
	sick          atomic.Int32 // how many more checks of a sick tree crate cannot do
	lonely        bool         // a sick tree errs for ever, on a machine that is otherwise well
	mu            sync.Mutex
	checked       []string // each run's changes, as their subjects, in the order the runs started
}

func newFixture(t *testing.T, decl string) *fixture {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // the machine's health is the test's own
	dir := t.TempDir()
	f := &fixture{t: t, client: filepath.Join(dir, "client")}
	bare := filepath.Join(dir, "repo.git")
	f.git(dir, "init", "-q", "--bare", "-b", "main", bare)
	f.git(dir, "init", "-q", "-b", "main", f.client)
	f.write("crate.toml", "crate = \"5\"\n"+decl)
	f.write("file", "one\n")
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", "base")
	f.git(f.client, "push", "-q", bare, "main")
	r, err := Open(bare)
	if err != nil {
		t.Fatal(err)
	}
	f.repo = r
	return f
}

func (f *fixture) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *fixture) write(path, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.client, path), []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// change makes a commit on main as the client last fetched it, with the files given, and puts it in the queue.
func (f *fixture) change(subject string, files map[string]string) string {
	f.t.Helper()
	return f.changeFrom(subject, files, "")
}

// changeFrom is change for a change the intake took from branch.
func (f *fixture) changeFrom(subject string, files map[string]string, branch string) string {
	f.t.Helper()
	f.git(f.client, "checkout", "-q", "--detach", "main")
	for path, body := range files {
		f.write(path, body)
	}
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", subject)
	sha := f.git(f.client, "rev-parse", "HEAD")
	f.git(f.client, "push", "-q", f.repo.Bare, "HEAD:"+queueRef(sha))
	if _, err := f.repo.enter(sha, branch); err != nil {
		f.t.Fatal(err)
	}
	return sha
}

// check is the stand-in: red fails, slow takes a while, and it counts how many run at once.
func (f *fixture) check(ctx context.Context, rn *run) error {
	n := f.running.Add(1)
	defer f.running.Add(-1)
	for m := f.most.Load(); n > m && !f.most.CompareAndSwap(m, n); m = f.most.Load() {
	}
	dir := f.repo.state("runs", itoa(rn.slot))
	subjects, _ := work(dir, "log", "--reverse", "--format=%s", rn.base+".."+rn.tip)
	f.mu.Lock()
	f.checked = append(f.checked, strings.ReplaceAll(subjects, "\n", ","))
	f.mu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, "slow")); err == nil {
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	} else {
		time.Sleep(200 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(dir, "red")); err == nil {
		rn.failure = failure{check: "test:red.sh", reason: "red.sh: it is red"}
		return fault.Change(ErrRefused)
	}
	if _, err := os.Stat(filepath.Join(dir, "sick")); err == nil {
		if f.lonely {
			_ = machine.Passed() // the rest of the machine passes between its runs
			return errors.New("podman exec exited 125: podman could not run just test")
		}
		if f.sick.Add(-1) >= 0 {
			return errors.New("podman images did not finish within 30s")
		}
	}
	return nil
}

func (f *fixture) work(window int) {
	f.t.Helper()
	done := make(chan error, 1)
	go func() { done <- f.repo.work(window, f.check, &f.out, nil) }()
	select {
	case err := <-done:
		if err != nil {
			f.t.Fatalf("work: %v\n%s", err, f.out.String())
		}
	case <-time.After(60 * time.Second):
		f.t.Fatalf("the worker did not finish\n%s", f.out.String())
	}
}

func (f *fixture) landed() string {
	out := f.git(f.repo.Bare, "log", "--reverse", "--format=%s", "main")
	return strings.ReplaceAll(strings.TrimPrefix(out, "base\n"), "\n", ",")
}

func (f *fixture) verdict(sha string) string {
	data, _ := os.ReadFile(f.repo.entryLog(sha))
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return lines[len(lines)-1]
}

func (f *fixture) empty() {
	f.t.Helper()
	q, err := f.repo.readQueue()
	if err != nil || len(q) != 0 {
		f.t.Errorf("expected the queue empty, got %+v, %v", q, err)
	}
	if refs := f.git(f.repo.Bare, "for-each-ref", "refs/queue/"); refs != "" {
		f.t.Errorf("expected no queue refs, got %s", refs)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// Two changes land in order, checked side by side: the second on top of the first.
func TestTwoChangesLandInOrderCheckedSideBySide(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	a := f.change("a", map[string]string{"a": "a\n", "slow": "x\n"})
	b := f.change("b", map[string]string{"b": "b\n"})
	f.work(2)
	if got := f.landed(); got != "a,b" {
		t.Errorf("main: expected a then b, got %q", got)
	}
	if f.most.Load() != 2 {
		t.Errorf("expected two checks at once, got at most %d", f.most.Load())
	}
	if !strings.HasPrefix(f.verdict(a), landedPrefix) || !strings.HasPrefix(f.verdict(b), landedPrefix) {
		t.Errorf("verdicts: %q, %q", f.verdict(a), f.verdict(b))
	}
	f.empty()
}

// A red change at the head leaves the queue with its verdict; the change behind it lands without it.
func TestARedHeadLeavesAndTheNextLandsWithoutIt(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	a := f.change("a", map[string]string{"red": "x\n"})
	b := f.change("b", map[string]string{"b": "b\n"})
	f.work(2)
	if got := f.landed(); got != "b" {
		t.Errorf("main: expected only b, got %q", got)
	}
	if !strings.HasPrefix(f.verdict(a), notLandedPrefix) || !strings.HasPrefix(f.verdict(b), landedPrefix) {
		t.Errorf("verdicts: %q, %q", f.verdict(a), f.verdict(b))
	}
	if refs := f.git(f.repo.Bare, "for-each-ref", "--format=%(refname)", "refs/landed/"); refs != landedRef(b) {
		t.Errorf("refs/landed: expected b's alone, got %q", refs)
	}
	f.empty()
}

// A red batch is split in halves until the red change is alone; every other change lands, in order.
func TestARedBatchIsBisectedToItsCulprit(t *testing.T) {
	f := newFixture(t, "batch = 4\n")
	a := f.change("a", map[string]string{"a": "a\n"})
	b := f.change("b", map[string]string{"b": "b\n"})
	c := f.change("c", map[string]string{"red": "x\n"})
	d := f.change("d", map[string]string{"d": "d\n"})
	f.work(1)
	if got := f.landed(); got != "a,b,d" {
		t.Errorf("main: expected a, b, d, got %q", got)
	}
	if got := strings.Join(f.checked, " | "); got != "a,b,c,d | a,b | c,d | c | d" {
		t.Errorf("the runs: got %q", got)
	}
	for _, sha := range []string{a, b, d} {
		if !strings.HasPrefix(f.verdict(sha), landedPrefix) {
			t.Errorf("%s: %q", sha, f.verdict(sha))
		}
	}
	if !strings.HasPrefix(f.verdict(c), notLandedPrefix) {
		t.Errorf("c: %q", f.verdict(c))
	}
	f.empty()
}

// A run that fails behind a run still checking waits for it: the head lands, then the failure is decided.
func TestAFailBehindAPendingHeadWaitsForIt(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.change("a", map[string]string{"a": "a\n", "slow": "x\n"})
	b := f.change("b", map[string]string{"red": "x\n"})
	f.work(2)
	if got := f.landed(); got != "a" {
		t.Errorf("main: expected a, got %q", got)
	}
	if !strings.HasPrefix(f.verdict(b), notLandedPrefix) {
		t.Errorf("b: %q", f.verdict(b))
	}
	f.empty()
}

// A change that leaves while it is checked never lands; the change behind it is checked again without it.
func TestAChangeThatLeavesNeverLands(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	a := f.change("a", map[string]string{"a": "a\n", "slow": "x\n"})
	f.change("b", map[string]string{"b": "b\n"})
	go func() {
		time.Sleep(500 * time.Millisecond)
		if err := f.repo.Leave(a, "it left"); err != nil {
			t.Error(err)
		}
	}()
	f.work(2)
	if got := f.landed(); got != "b" {
		t.Errorf("main: expected only b, got %q", got)
	}
	if f.verdict(a) != notLandedPrefix+"it left" {
		t.Errorf("a: %q", f.verdict(a))
	}
	f.empty()
}

// A jump puts a change first, checked alone; the runs start again behind it.
func TestAJumpLandsFirst(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.change("a", map[string]string{"a": "a\n", "slow": "x\n"})
	b := f.change("b", map[string]string{"b": "b\n"})
	go func() {
		time.Sleep(500 * time.Millisecond)
		if err := f.repo.Jump(b); err != nil {
			t.Error(err)
		}
	}()
	f.work(1)
	if got := f.landed(); got != "b,a" {
		t.Errorf("main: expected b then a, got %q", got)
	}
	f.empty()
}

// A change that does not apply on main leaves the queue, and its verdict names the file. Behind a change that lands,
// it waits for that change, and then does not apply on the new main.
func TestAChangeThatDoesNotApplyLeaves(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.change("a", map[string]string{"file": "a\n"})
	b := f.change("b", map[string]string{"file": "b\n"})
	f.work(2)
	if got := f.landed(); got != "a" {
		t.Errorf("main: expected a, got %q", got)
	}
	if v := f.verdict(b); !strings.HasPrefix(v, notLandedPrefix) || !strings.Contains(v, "file") {
		t.Errorf("b: %q", v)
	}
	f.empty()
}

// An update bot's head that does not apply on main is stale, not wrong: the bot made it from a main before an earlier
// head of its branch landed (a Renovate pass reads main once, and an earlier head lands during the pass). It leaves
// with the verdict stale, and crate says the event stale with the repo, so the bot is asked to make the branch again
// from the new main.
func TestAnIntakeHeadThatDoesNotApplyOnMainIsStale(t *testing.T) {
	t.Setenv(EventsEnv, t.TempDir())
	f := newFixture(t, "batch = 1\n")
	f.write("pin", "v334\n")
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", "v334")
	f.git(f.client, "push", "-q", f.repo.Bare, "main")
	h1 := f.changeFrom("v335", map[string]string{"pin": "v335\n"}, "renovate/x")
	f.work(1)
	if got := f.landed(); got != "v334,v335" || !strings.HasPrefix(f.verdict(h1), landedPrefix) {
		t.Fatalf("h1: main %q, %q", got, f.verdict(h1))
	}
	h2 := f.changeFrom("v336", map[string]string{"pin": "v336\n"}, "renovate/x") // the same pass: from v334
	f.work(1)
	if got := f.landed(); got != "v334,v335" {
		t.Errorf("main: expected v334,v335, got %q", got)
	}
	if v := f.verdict(h2); !strings.HasPrefix(v, notLandedPrefix+"stale: it does not apply on main (pin)") {
		t.Errorf("h2: %q", v)
	}
	if total := landTotal(t, f, h2); total.Verdict != record.Stale || total.Reason == "" || total.LogRef == "" {
		t.Errorf("h2's land on the record: %+v", total)
	}
	data, err := os.ReadFile(filepath.Join(EventsDir(), EventStale))
	if fields := strings.Fields(string(data)); err != nil || len(fields) != 3 || fields[0] != f.repo.Name() || fields[1] != h2 {
		t.Errorf("the event stale: %q, %v", data, err)
	}
	f.empty()
}

// A person's change that does not apply on main is wrong: it fails, and no bot is asked for anything.
func TestAPersonsChangeThatDoesNotApplyOnMainFails(t *testing.T) {
	t.Setenv(EventsEnv, t.TempDir())
	f := newFixture(t, "batch = 1\n")
	f.change("a", map[string]string{"file": "a\n"})
	f.work(1)
	b := f.change("b", map[string]string{"file": "b\n"})
	f.work(1)
	if v := f.verdict(b); v != notLandedPrefix+"it does not apply on main (file); rebase onto server/main and land again" {
		t.Errorf("b: %q", v)
	}
	if total := landTotal(t, f, b); total.Verdict != record.Fail {
		t.Errorf("b's land on the record: %+v", total)
	}
	if _, err := os.Stat(filepath.Join(EventsDir(), EventStale)); err == nil {
		t.Error("a person's change said the event stale")
	}
}

// landTotal is the total line of sha's land on the record.
func landTotal(t *testing.T, f *fixture, sha string) record.Line {
	t.Helper()
	data, err := os.ReadFile(f.repo.state("log.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var total record.Line
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var line record.Line
		if err := json.Unmarshal([]byte(l), &line); err != nil {
			t.Fatalf("not a JSON line: %q", l)
		}
		if line.Layer == record.LayerLand && line.Step == record.Total && line.Commit == sha {
			total = line
		}
	}
	return total
}

// A change that does not apply on a change ahead of it in its batch waits for that change. The change ahead fails and
// leaves, so the change that waited applies on main, and lands.
func TestAConflictInABatchWaitsForTheChangeAhead(t *testing.T) {
	f := newFixture(t, "batch = 4\n")
	a := f.change("a", map[string]string{"file": "a\n", "red": "x\n"})
	b := f.change("b", map[string]string{"file": "b\n"})
	f.work(1)
	if got := f.landed(); got != "b" {
		t.Errorf("main: expected b, got %q", got)
	}
	if !strings.HasPrefix(f.verdict(a), notLandedPrefix) {
		t.Errorf("a: %q", f.verdict(a))
	}
	if !strings.HasPrefix(f.verdict(b), landedPrefix) {
		t.Errorf("b: %q", f.verdict(b))
	}
	log, _ := os.ReadFile(f.repo.entryLog(b))
	if !strings.Contains(string(log), "it does not apply on the changes ahead of it (file); it waits for them") {
		t.Errorf("expected b's log to say it waits, got:\n%s", log)
	}
	f.empty()
}

// A change that does not apply on the run ahead of it waits for that run. The run fails and its change leaves, so the
// change that waited applies on main, and lands.
func TestAConflictWithARunAheadWaitsForIt(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	a := f.change("a", map[string]string{"file": "a\n", "red": "x\n", "slow": "x\n"})
	b := f.change("b", map[string]string{"file": "b\n"})
	f.work(2)
	if got := f.landed(); got != "b" {
		t.Errorf("main: expected b, got %q", got)
	}
	if !strings.HasPrefix(f.verdict(a), notLandedPrefix) {
		t.Errorf("a: %q", f.verdict(a))
	}
	if !strings.HasPrefix(f.verdict(b), landedPrefix) {
		t.Errorf("b: %q", f.verdict(b))
	}
	f.empty()
}

// A change based on an older main is picked onto main: it lands on top, with its author kept.
func TestAChangeOnAnOlderMainLandsOnTop(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.change("a", map[string]string{"a": "a\n"})
	b := f.change("b", map[string]string{"b": "b\n"})
	f.work(1)
	if got := f.landed(); got != "a,b" {
		t.Errorf("main: expected a then b, got %q", got)
	}
	if f.git(f.repo.Bare, "rev-parse", "main") == b {
		t.Errorf("b was on the old main: expected it picked onto a, as a new commit")
	}
	if got := f.git(f.repo.Bare, "log", "-1", "--format=%an %cn", "main"); got != "t crate" {
		t.Errorf("author and committer: expected t crate, got %q", got)
	}
	if got, main := f.git(f.repo.Bare, "rev-parse", landedRef(b)), f.git(f.repo.Bare, "rev-parse", "main"); got != main {
		t.Errorf("refs/landed/<b>: expected main, %s, got %s", main, got)
	}
}

// Main moved under the queue: no run lands on a main it was not built on; the runs start again on the new main.
func TestMainMovedUnderTheQueueStartsAgain(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.change("a", map[string]string{"a": "a\n", "slow": "x\n"})
	go func() {
		time.Sleep(500 * time.Millisecond)
		f.git(f.client, "checkout", "-q", "--detach", "main")
		f.write("other", "o\n")
		f.git(f.client, "add", "-A")
		f.git(f.client, "commit", "-qm", "other")
		f.git(f.client, "push", "-q", f.repo.Bare, "HEAD:main")
	}()
	f.work(1)
	if got := f.landed(); got != "other,a" {
		t.Errorf("main: expected other then a, got %q", got)
	}
}

// A run that crate could not check decides nothing: its change stays, unsplit, is checked again, and lands once crate
// can check it. Its log says it waits.
func TestAnErrorKeepsTheChangeQueuedAndUnsplitAndItLandsLater(t *testing.T) {
	f := newFixture(t, "batch = 2\n")
	f.sick.Store(1)
	a := f.change("a", map[string]string{"a": "a\n", "sick": "x\n"})
	b := f.change("b", map[string]string{"b": "b\n"})
	f.work(1)
	if got := f.landed(); got != "a,b" {
		t.Errorf("main: expected a then b, got %q", got)
	}
	if len(f.checked) != 2 || f.checked[0] != "a,b" || f.checked[1] != "a,b" {
		t.Errorf("expected the batch checked twice, whole, got %q", f.checked)
	}
	log, _ := os.ReadFile(f.repo.entryLog(a))
	if !strings.Contains(string(log), "crate could not check it (podman images did not finish within 30s); it waits") {
		t.Errorf("expected a's log to say it waits, got:\n%s", log)
	}
	if !strings.HasPrefix(f.verdict(a), landedPrefix) || !strings.HasPrefix(f.verdict(b), landedPrefix) {
		t.Errorf("verdicts: %q, %q", f.verdict(a), f.verdict(b))
	}
	if h, _ := machine.ReadHealth(); h.Errors != 0 || h.Paused != "" {
		t.Errorf("expected the pass to set the machine's health back, got %+v", h)
	}
	f.empty()
}

// Errors in a row pause the machine: the worker stops, no change leaves, and the next worker starts none. Once the
// machine is well (the probe passed), the changes land.
func TestErrorsInARowPauseTheMachineAndNothingIsRefused(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.sick.Store(100)
	a := f.change("a", map[string]string{"a": "a\n", "sick": "x\n"})
	f.change("b", map[string]string{"b": "b\n"})
	f.work(1)
	h, _ := machine.ReadHealth()
	if h.Paused != "podman images did not finish within 30s" {
		t.Fatalf("expected the machine paused on the error, got %+v", h)
	}
	if len(f.checked) != machine.PauseAfter {
		t.Errorf("expected %d checks before the pause, got %q", machine.PauseAfter, f.checked)
	}
	q, _ := f.repo.readQueue()
	if len(q) != 2 || q[0].Sha != a || q[0].Errors != machine.PauseAfter {
		t.Fatalf("expected both changes still queued, a first with %d errors, got %+v", machine.PauseAfter, q)
	}
	if state, err := f.repo.startWorker(); err != nil || state != WorkerPaused {
		t.Errorf("expected no worker to start on a paused machine, got %q, %v", state, err)
	}
	f.sick.Store(0)
	if err := machine.Passed(); err != nil {
		t.Fatal(err)
	}
	f.work(1)
	if got := f.landed(); got != "a,b" {
		t.Errorf("main: expected a then b once the machine is well, got %q", got)
	}
	f.empty()
}

// A change that crate cannot check, on a machine that checks the rest, leaves after PauseAfter errors with the
// verdict error, which asks its pusher to land it again; the change behind it lands.
func TestAChangeThatErrsAloneLeavesWithTheVerdictError(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.lonely = true
	a := f.change("a", map[string]string{"a": "a\n", "sick": "x\n"})
	f.change("b", map[string]string{"b": "b\n"})
	f.work(1)
	if got := f.landed(); got != "b" {
		t.Errorf("main: expected b alone, got %q", got)
	}
	want := notLandedPrefix + "error: crate could not check it 3 times (podman exec exited 125: podman could not run just test); land it again"
	if got := f.verdict(a); got != want {
		t.Errorf("a's verdict:\n got %q\nwant %q", got, want)
	}
	if h, _ := machine.ReadHealth(); h.Paused != "" {
		t.Errorf("expected the machine not paused, got %+v", h)
	}
	f.empty()
}

func TestOpenRefusesAPathThatIsNotABareRepo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "core@localhost:git", "repo.git")
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "is not a bare repo") {
		t.Fatalf("Open: expected it to refuse, got %v", err)
	}
	if made, _ := os.ReadDir(dir); len(made) > 0 {
		t.Errorf("the folder: expected nothing made, got %v", made)
	}
}

// A red change's land run on the record says what failed, why and where the output is; a green one says which commit
// of main it became.
func TestALandsRecordSaysWhatFailedAndWhatLanded(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.change("a", map[string]string{"a": "a\n"})
	red := f.change("b", map[string]string{"red": "x\n"})
	f.work(1)
	main := f.git(f.repo.Bare, "rev-parse", "main")

	var passed, failed record.Line
	data, err := os.ReadFile(f.repo.state("log.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var line record.Line
		if err := json.Unmarshal([]byte(l), &line); err != nil {
			t.Fatalf("not a JSON line: %q", l)
		}
		if line.Layer == record.LayerLand && line.Step == record.Total {
			if line.Verdict == record.Pass {
				passed = line
			} else {
				failed = line
			}
		}
	}
	if passed.Landed != main || len(passed.Landed) != 40 {
		t.Errorf("the land that passed: landed = %q, want main %q", passed.Landed, main)
	}
	if failed.Commit != red || failed.Verdict != record.Fail || failed.FailedCheck != "test:red.sh" || failed.Reason != "red.sh: it is red" {
		t.Errorf("the land that failed: %+v", failed)
	}
	if want := record.Ref(f.repo.entryLog(red)); failed.LogRef != want {
		t.Errorf("log_ref = %q, want the change's log %q", failed.LogRef, want)
	}
}

// Who sent a change reads what became of it from the logs of its repo: its place in the queue, whether it is checked now, and
// its verdict with why, on one line.
func TestTheLogsSayWhatBecameOfAChange(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	says := func(sha, want string) {
		t.Helper()
		if got := Said(f.repo.Name(), sha); !strings.HasPrefix(got, want) || strings.Contains(got, "\n") {
			t.Errorf("expected %q, got %q", want, got)
		}
	}
	red := f.change("a", map[string]string{"red": "x\n", "slow": "x\n"})
	green := f.change("b", map[string]string{"b": "b\n"})
	says(red, "is in the queue, place 1 of 2")
	says(green, "is in the queue, place 2 of 2")
	checked := make(chan string)
	go func() {
		for range 200 {
			if time.Sleep(20 * time.Millisecond); strings.Contains(Said(f.repo.Name(), red), "checked") {
				break
			}
		}
		checked <- Said(f.repo.Name(), red)
	}()
	f.work(1)
	if got := <-checked; got != "is in the queue, place 1 of 2, and is checked now" {
		t.Errorf("while it is checked: %q", got)
	}
	says(red, "was refused at test:red.sh: red.sh: it is red. All of it: "+f.repo.entryLog(red))
	says(green, "landed as "+short(f.repo.main()))
	says(strings.Repeat("0", 40), "")
	again, err := f.repo.enter(red, "")
	if err != nil || again != 1 {
		t.Fatal(again, err)
	}
	says(red, "is in the queue, place 1 of 1")
	if err := f.repo.Leave(red, "it left the queue: its ref was deleted"); err != nil {
		t.Fatal(err)
	}
	says(red, "was refused: it left the queue: its ref was deleted")
}

// A worker whose install is no longer the current one takes no more runs once those it has end, and goes on as the
// current release: the same arguments, the binary the link names. The queue is not left: a change it had not taken
// waits for the new binary.
func TestAWorkerGoesOnAsTheCurrentRelease(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.change("a", map[string]string{"a": "a\n"})
	f.change("b", map[string]string{"b": "b\n"})
	var execs []string
	was := execve
	execve = func(binary string, argv, env []string) error { execs = append(execs, binary); return nil }
	defer func() { execve = was }()
	// a release is installed once the first change is under way
	newer := func() (string, error) {
		f.mu.Lock()
		started := len(f.checked) > 0
		f.mu.Unlock()
		if started {
			return "/usr/local/lib/crate/9.9.9/bin/crate", nil
		}
		return "", nil
	}
	done := make(chan error, 1)
	go func() { done <- f.repo.work(1, f.check, &f.out, newer) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("work: %v\n%s", err, f.out.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the worker did not finish\n%s", f.out.String())
	}
	if got := f.landed(); got != "a" {
		t.Errorf("main: the run under way should land, and no other start: got %q\n%s", got, f.out.String())
	}
	if len(execs) != 1 || execs[0] != "/usr/local/lib/crate/9.9.9/bin/crate" {
		t.Errorf("the worker should go on as the new release once: %v\n%s", execs, f.out.String())
	}
	if q, _ := f.repo.readQueue(); len(q) != 1 {
		t.Errorf("the change it did not take should wait for the new binary: %+v", q)
	}
}

// The install's link decides: a worker from an old version is told the current one's binary, the current one is told
// nothing, and a layout with no link is left alone.
func TestNewerThanReadsTheInstallsCurrentLink(t *testing.T) {
	root := t.TempDir()
	for _, v := range []string{"7.1.0", "7.2.1"} {
		if err := os.MkdirAll(filepath.Join(root, v, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, v, "bin", "crate"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old, cur := filepath.Join(root, "7.1.0", "bin", "crate"), filepath.Join(root, "7.2.1", "bin", "crate")
	if got, err := newerThan(old); err != nil || got != "" {
		t.Fatalf("with no link: %q, %v", got, err)
	}
	if err := os.Symlink("7.2.1", filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	if got, err := newerThan(old); err != nil || got != cur {
		t.Errorf("an old worker: %q, %v, want %q", got, err, cur)
	}
	if got, err := newerThan(cur); err != nil || got != "" {
		t.Errorf("the current worker: %q, %v", got, err)
	}
	// reached through the link, as a hook does: still the current one
	if got, err := newerThan(filepath.Join(root, "current", "bin", "crate")); err != nil || got != "" {
		t.Errorf("through the link: %q, %v", got, err)
	}
	// a link to a release with no binary is an error, and the worker goes on as it is
	if err := os.Remove(filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "8.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("8.0.0", filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	if got, err := newerThan(old); err == nil || got != "" {
		t.Errorf("a link to an empty release: %q, %v", got, err)
	}
}

// A run's output is kept for OutputKeep, then swept: an older file goes, a newer one and anything else stays.
func TestSweepRemovesOldRunOutput(t *testing.T) {
	f := newFixture(t, "")
	dir := f.repo.outputDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, age := range map[string]time.Duration{"check-old.log": OutputKeep + time.Hour, "check-new.log": time.Hour} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := f.repo.Sweep(now); err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v, want 1", n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "check-old.log")); err == nil {
		t.Error("the old output stays")
	}
	if _, err := os.Stat(filepath.Join(dir, "check-new.log")); err != nil {
		t.Error("the new output went")
	}
	if n, err := newFixture(t, "").repo.Sweep(now); err != nil || n != 0 {
		t.Errorf("a repo with no output: %d, %v", n, err)
	}
}

// A worker told to stop (SIGTERM) while a check runs cancels it, waits until the check has taken its system apart
// (its own cleanup runs: that is what a stopped check's pods, containers and network need), and ends. The change stays in
// the queue, with no verdict, for the next worker.
func TestAStoppedWorkerEndsItsChecksAndLeavesTheirChangesQueued(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	a := f.change("a", map[string]string{"a": "a\n", "slow": "x\n"})
	started := make(chan struct{})
	var cleaned atomic.Bool
	check := func(ctx context.Context, rn *run) error {
		close(started)
		<-ctx.Done()
		time.Sleep(300 * time.Millisecond) // the system's removal
		cleaned.Store(true)
		return ctx.Err()
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.repo.workUntil(ctx, 1, check, &f.out, nil) }()
	<-started
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("work: %v\n%s", err, f.out.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("the worker did not end\n%s", f.out.String())
	}
	if !cleaned.Load() {
		t.Error("the worker ended before the check took its system apart")
	}
	if q, _ := f.repo.readQueue(); len(q) != 1 || q[0].Sha != a {
		t.Errorf("the change should stay queued: %+v", q)
	}
	if v := f.verdict(a); strings.HasPrefix(v, landedPrefix) || strings.HasPrefix(v, notLandedPrefix) {
		t.Errorf("a stopped check gives no verdict: %q", v)
	}
}
