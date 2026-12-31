package gate

// crate stopped between two steps of a change's way: the steps before the stop are run, the rest are not, and the next start
// of the worker answers for the change. Each case is a place where a stop leaves something half done.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/record"
)

// starts says what a start of the repo's worker finds to do, with the worker's lock held so that none runs beside the test.
func (f *fixture) starts() string {
	f.t.Helper()
	if err := os.MkdirAll(f.repo.state(), 0o755); err != nil {
		f.t.Fatal(err)
	}
	unlock, err := f.repo.lock("worker.lock")
	if err != nil {
		f.t.Fatal(err)
	}
	defer unlock()
	state, err := f.repo.startWorker()
	if err != nil {
		f.t.Fatal(err)
	}
	return state
}

// head is the run of the changes as the worker makes it, its check passed.
func (f *fixture) head(shas ...string) *run {
	f.t.Helper()
	q, err := f.repo.readQueue()
	if err != nil {
		f.t.Fatal(err)
	}
	var changes []Entry
	for _, sha := range shas {
		changes = append(changes, q[position(q, sha)])
	}
	base := f.repo.main()
	t, err := f.repo.build(f.repo.state("runs", "0"), base, true, changes)
	if err != nil || len(t.in) != len(shas) {
		f.t.Fatalf("the run's tree: %+v, %v", t, err)
	}
	return &run{changes: t.in, base: base, tip: t.tip, done: true}
}

// Stopped just after main moved: the change is on main, out of the queue, with no copy, no version and no answer. The next
// start gives it all three. The second change of the run was made from an older main, so main holds it as another commit.
func TestAStopAfterMainMovedIsFinishedByTheNextStart(t *testing.T) {
	f := newFixture(t, "ship = \"source\"\n")
	github := filepath.Join(t.TempDir(), "github.git")
	f.git(f.client, "init", "-q", "--bare", "-b", "main", github)
	f.git(f.repo.Bare, "remote", "add", "github", github)
	f.git(f.repo.Bare, "tag", "v0.1.0", "main")
	a := f.change("fix: a", map[string]string{"a": "a\n"})
	b := f.changeFrom("fix: b", map[string]string{"b": "b\n"}, "renovate/b")
	f.git(f.repo.Bare, "update-ref", "refs/intake/renovate/b", b)
	head := f.head(a, b)
	if _, err := f.repo.land(head); err != nil {
		t.Fatal(err)
	}

	if got := f.starts(); got != WorkerRunning {
		t.Errorf("a change on main with no answer: expected the start to find work, got %s", got)
	}
	f.work(1)
	if len(f.checked) != 0 {
		t.Errorf("expected no new check of what is on main, got %q", f.checked)
	}
	for _, sha := range []string{a, b} {
		if got, want := f.verdict(sha), landedPrefix+short(sha)+" as "+short(head.tip); got != want {
			t.Errorf("the answer: expected %q, got %q", want, got)
		}
		if got := f.git(f.repo.Bare, "rev-parse", landedRef(sha)); got != head.tip {
			t.Errorf("refs/landed: expected %s, got %s", head.tip, got)
		}
		if total := landTotal(t, f, sha); total.Verdict != record.Pass || total.Landed != head.tip || total.DurationS > 60 {
			t.Errorf("the land on the record: %+v", total)
		}
	}
	if got := f.git(github, "rev-parse", "main", "v0.1.1"); got != head.tip+"\n"+head.tip {
		t.Errorf("GitHub: expected main and v0.1.1 at %s, got %s", head.tip, got)
	}
	if log, _ := os.ReadFile(f.repo.state("log.jsonl")); !strings.Contains(string(log), `"layer":"status"`) {
		t.Error("expected the bot's change to get its status")
	}
	f.empty()
	if got := f.starts(); got != WorkerIdle {
		t.Errorf("once answered: expected nothing to start for, got %s", got)
	}
}

// Stopped between the move of main and the write of the queue: the change is on main, and in the queue still. It is answered,
// not checked again: a check that then failed would say "not landed" of what is on main.
func TestAStopBeforeTheQueueIsWrittenIsNoSecondCheck(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.change("a", map[string]string{"a": "a\n"})
	f.work(1)
	b := f.change("b", map[string]string{"b": "b\n"}) // from the older main, so main holds it as another commit
	was, _ := os.ReadFile(f.repo.state("queue.json"))
	head := f.head(b)
	if _, err := f.repo.land(head); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.repo.state("queue.json"), was, 0o644); err != nil {
		t.Fatal(err)
	}
	f.checked = nil
	f.work(1)
	if got := f.verdict(b); got != landedPrefix+short(b)+" as "+short(head.tip) || len(f.checked) != 0 {
		t.Errorf("b: %q, after the checks %q", got, f.checked)
	}
	f.empty()
}

// Stopped after the answer, before its place was given up: the place goes, and the answer is not said twice.
func TestAStopAfterTheAnswerSaysItOnce(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	a := f.change("a", map[string]string{"a": "a\n"})
	f.work(1)
	f.git(f.repo.Bare, "update-ref", queueRef(a), a)
	f.work(1)
	log, _ := os.ReadFile(f.repo.entryLog(a))
	if n := strings.Count(string(log), landedPrefix); n != 1 {
		t.Errorf("expected one answer, got %d in\n%s", n, log)
	}
	f.empty()
}

// A push that git took and crate did not queue (a stop between the two, or a log that could not be made) goes in at the next
// start, and is checked. So does a change that a stop took out of the queue before its answer: its log goes on.
func TestAPushThatNeverGotInGoesInAtTheNextStart(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	a := f.change("a", map[string]string{"a": "a\n"})
	red := f.change("red", map[string]string{"red": "x\n"})
	appendTo(f.repo.entryLog(red), "its output")
	if err := os.WriteFile(f.repo.state("queue.json"), []byte("[]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.repo.entryLog(a)); err != nil {
		t.Fatal(err)
	}
	if got := f.starts(); got != WorkerRunning {
		t.Errorf("two changes outside the queue: expected the start to find work, got %s", got)
	}
	f.work(1)
	if got := f.landed(); got != "a" {
		t.Errorf("main: expected a, got %q", got)
	}
	if !strings.HasPrefix(f.verdict(a), landedPrefix) || !strings.HasPrefix(f.verdict(red), notLandedPrefix) {
		t.Errorf("answers: %q, %q", f.verdict(a), f.verdict(red))
	}
	if log, _ := os.ReadFile(f.repo.entryLog(red)); !strings.HasPrefix(string(log), "its output\n") {
		t.Errorf("expected the log of a change that was in the queue to go on, got\n%s", log)
	}
	f.empty()
}

// A change that landed and was reverted, and is sent again, did not land by its first land: found outside the queue, it is
// checked, and lands again.
func TestARevertedChangeFoundOutsideTheQueueIsNotCalledLanded(t *testing.T) {
	f := newFixture(t, "batch = 1\n")
	f.change("z", map[string]string{"z": "z\n"})
	f.work(1)
	a := f.change("a", map[string]string{"a": "a\n"}) // lands as another commit, so the door takes it again
	f.work(1)
	f.git(f.client, "fetch", "-q", f.repo.Bare, "main")
	f.git(f.client, "checkout", "-q", "--detach", "FETCH_HEAD")
	f.git(f.client, "revert", "--no-edit", "HEAD")
	f.git(f.client, "push", "-q", f.repo.Bare, "HEAD:main")
	f.git(f.client, "push", "-q", f.repo.Bare, a+":"+queueRef(a))
	f.checked = nil
	f.work(1)
	if len(f.checked) != 1 || f.git(f.repo.Bare, "show", "main:a") != "a" {
		t.Errorf("expected a checked and on main again, got the checks %q and main %q", f.checked, f.landed())
	}
	if got, main := f.verdict(a), f.repo.main(); got != landedPrefix+short(a)+" as "+short(main) {
		t.Errorf("a: %q, main %s", got, main)
	}
	f.empty()
}
