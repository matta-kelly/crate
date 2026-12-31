package gate

import (
	"context"
	"fmt"
	"io"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/record"
)

// The worker: the one process per repo that checks the queue's changes and moves main. It keeps a window of runs,
// as many as the machine checks at once, each on its own slot. Run n's tree is run n-1's tip and its own changes on
// top, so the runs check side by side what main will be, in order. The head run that passes moves main to its tip;
// a run that fails is decided once every run ahead of it has passed, and the runs behind it start again without it.
// A run that crate could not check (an error: its machine failed, not the change) decides nothing: its changes stay
// at the front and are checked again. A change that does not apply on the run ahead of it waits for that run to land
// or leave, and no run starts behind it until then: its conflict is decided on main. The machine counts its errors in
// a row and pauses at machine.PauseAfter, and while it is paused the worker starts no run, and stops once its runs
// under way have ended.

// run is one check of a batch of changes, on the tree of base and those changes.
type run struct {
	slot    int
	changes []Entry
	base    string
	tip     string
	cancel  context.CancelFunc
	done    bool
	err     error   // nil when its check passed
	failure failure // what the check that failed says of itself, when it says
	holds   bool    // the change after it does not apply on its tip, so it waits for this run to land or leave
}

func (rn *run) shas() []string { return shasOf(rn.changes) }

// checker checks a run's tree in the checkout of its slot; nil is a pass. The repo's own runs the repo's check.
type checker func(ctx context.Context, rn *run) error

type worker struct {
	r       *Repo
	window  int
	check   checker
	runs    []*run // in queue order; runs[0] is the head
	busy    []bool // a slot is busy until its check returns, cancelled or not
	results chan *run
	out     io.Writer
	marked  string // the runs' changes as queue.json last showed them
	newer   upgrader
	ctx     context.Context // ends when crate is told to stop
}

// Work runs the repo's worker until the queue is empty. When another worker runs, it returns at once. A worker keeps
// the binary it started with only while the install it came from is the current one (Upgrade): once a new release is
// installed, it finishes the runs it has, takes none more, and goes on as the new release.
func (r *Repo) Work(out io.Writer) error {
	return r.work(machine.Window(machine.Check), r.checkRun, out, upgrade)
}

// An upgrader says that a newer install than the worker's own is there, and what to run as: the binary of the install
// that is current now, or "" when the worker's own is current.
type upgrader func() (binary string, err error)

func (r *Repo) work(window int, check checker, out io.Writer, newer upgrader) error {
	// crate stopped by its unit or a hang-up: the runs under way are stopped, each removes its own pods, containers and
	// network, and the worker ends once they have. A kill that cannot be caught leaves them to the next check of the slot.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	return r.workUntil(ctx, window, check, out, newer)
}

// workUntil is work until ctx ends.
func (r *Repo) workUntil(ctx context.Context, window int, check checker, out io.Writer, newer upgrader) error {
	unlock, ok, err := r.tryLock("worker.lock")
	if err != nil || !ok {
		return err
	}
	w := &worker{r: r, window: max(window, 1), check: check, busy: make([]bool, max(window, 1)),
		results: make(chan *run), out: out, newer: newer, ctx: ctx}
	r.resume(out)
	for {
		w.loop()
		unlock()
		if ctx.Err() != nil {
			return nil
		}
		// A change that entered as the loop ended finds no worker: look once more, after the lock is free.
		if q, err := r.readQueue(); err != nil || len(q) == 0 || paused() {
			return err
		}
		// More changes wait, and no run is under way: the one safe moment to become the current release.
		if binary := w.upgrade(); binary != "" {
			fmt.Fprintf(out, "crate: a newer release is installed: this worker goes on as %s\n", binary)
			return reexec(binary)
		}
		if unlock, ok, err = r.tryLock("worker.lock"); err != nil || !ok {
			return err
		}
	}
}

// upgrade is the binary this worker is to go on as, or "" to go on as it is. A link it cannot read is no reason to
// stop: the worker goes on with the binary it has.
func (w *worker) upgrade() string {
	if w.newer == nil {
		return ""
	}
	binary, err := w.newer()
	if err != nil {
		fmt.Fprintf(w.out, "crate: the install's current release: %v\n", err)
		return ""
	}
	return binary
}

// paused says the machine is paused; a health it cannot read is not a pause, so a worker never stops on it.
func paused() bool {
	h, err := machine.ReadHealth()
	return err == nil && h.Paused != ""
}

func (w *worker) loop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if w.ctx.Err() != nil {
			// told to stop: the runs under way are cancelled, their changes stay queued, and the worker ends when each run
			// has taken its system apart
			w.cancel(0, "crate was stopped")
			if !slices.Contains(w.busy, true) {
				return
			}
			select {
			case rn := <-w.results:
				w.finish(rn)
			case <-tick.C:
			}
			continue
		}
		q, err := w.r.readQueue()
		if err != nil {
			fmt.Fprintf(w.out, "crate: %v\n", err)
		} else {
			w.align(q)
			if w.settle() {
				continue
			}
			// A paused machine starts no run; a run under way ends as it ends, and a pass ends the pause. A newer
			// release stops the worker taking runs the same way: it drains, then work goes on as the new release.
			stop := paused() || w.upgrade() != ""
			if !stop {
				w.fill(q)
			}
			w.mark()
			if len(w.runs) == 0 && (len(q) == 0 || stop) && !slices.Contains(w.busy, true) {
				if stop && len(q) > 0 && paused() {
					fmt.Fprintln(w.out, "crate: the machine is paused; the worker stops, and crate apply starts it when the machine is well")
				}
				return
			}
		}
		select {
		case rn := <-w.results:
			w.finish(rn)
		case <-tick.C:
		}
	}
}

// align keeps the runs on the queue's front, in its order: from the first run whose changes are not the queue's
// next, every run is cancelled. A change that left, or one that jumped ahead, ends the runs from there on.
func (w *worker) align(q []Entry) {
	at := 0
	for i, rn := range w.runs {
		for _, sha := range rn.shas() {
			if at >= len(q) || q[at].Sha != sha {
				w.cancel(i, "the queue changed ahead of it")
				return
			}
			at++
		}
	}
}

// settle decides the head run while it is done: a pass moves main and lands its changes, a fail ejects or bisects,
// and an error keeps its changes at the front, to be checked again. It says whether the queue changed.
func (w *worker) settle() bool {
	changed := false
	for len(w.runs) > 0 && w.runs[0].done {
		head := w.runs[0]
		if head.err != nil {
			if fault.IsChange(head.err) {
				w.cancel(0, "a run ahead of it failed")
				w.fail(head)
			} else {
				w.cancel(0, "crate could not check a run ahead of it")
				w.erred(head.shas(), head.err)
			}
			return true
		}
		if err := machine.Passed(); err != nil {
			fmt.Fprintf(w.out, "crate: the machine's health: %v\n", err)
		}
		landed, err := w.r.land(head)
		if err != nil {
			fmt.Fprintf(w.out, "crate: run %d does not land: %v\n", head.slot, err)
			w.cancel(0, err.Error())
			return true
		}
		w.runs = w.runs[1:]
		fmt.Fprintf(w.out, "crate: main is %s: %s\n", short(head.tip), strings.Join(shorts(head.shas()), " "))
		// What follows the move (the copy, the release) is told to the changes' pushers before their verdict.
		logs, closeLogs := w.r.entryLogs(head.shas())
		w.r.publish(head.tip, io.MultiWriter(w.out, logs))
		closeLogs()
		for _, e := range landed {
			w.r.verdict(e, head.tip, "", failure{})
		}
		changed = true
	}
	return changed
}

// land moves main from the run's base to its tip and takes its changes out of the queue, as one step under the
// queue's lock, so a change that left meanwhile never lands. Main is moved by compare-and-swap: a main that is not
// the run's base is not moved. Each change's refs/landed is written in the same git transaction, so a crate that is stopped
// right after knows what landed, and as what (resume).
func (r *Repo) land(rn *run) ([]Entry, error) {
	var gone []Entry
	err := r.changeQueue(func(q []Entry) ([]Entry, error) {
		for _, sha := range rn.shas() {
			if position(q, sha) < 0 {
				return nil, fmt.Errorf("%s left the queue", short(sha))
			}
		}
		moves := "update refs/heads/main " + rn.tip + " " + rn.base + "\n"
		for _, sha := range rn.shas() {
			moves += "update " + landedRef(sha) + " " + rn.tip + "\n"
		}
		if err := r.gitIn(moves, "update-ref", "--stdin"); err != nil {
			return nil, fmt.Errorf("main is not moved from %s: %w", short(rn.base), err)
		}
		return slices.DeleteFunc(q, func(e Entry) bool {
			if slices.Contains(rn.shas(), e.Sha) {
				gone = append(gone, e)
				return true
			}
			return false
		}), nil
	})
	return gone, err
}

// fail decides a failed head: a change checked alone leaves the queue; a batch is split, each change's limit half
// the batch, so its halves are checked apart.
func (w *worker) fail(rn *run) {
	if len(rn.changes) == 1 {
		for _, e := range w.take(rn.shas()) {
			w.r.verdict(e, "", "its check failed (the output above)", rn.failure)
		}
		return
	}
	half := (len(rn.changes) + 1) / 2
	in := rn.shas()
	_ = w.r.changeQueue(func(q []Entry) ([]Entry, error) {
		for i := range q {
			if slices.Contains(in, q[i].Sha) {
				q[i].Limit = half
			}
		}
		return q, nil
	})
	for _, sha := range in {
		appendTo(w.r.entryLog(sha), fmt.Sprintf("crate: its batch of %d failed; checked again in batches of %d", len(in), half))
	}
}

// erred is a run that crate could not check. Its changes stay in the queue, unsplit, and are checked again, and the
// machine counts the error. A change with machine.PauseAfter errors of its own, on a machine that is not paused,
// leaves with the verdict error: it is the one that crate cannot check, so its pusher lands it again.
func (w *worker) erred(shas []string, err error) {
	why := firstLine(err)
	h, herr := machine.Erred(why)
	if herr != nil {
		fmt.Fprintf(w.out, "crate: the machine's health: %v\n", herr)
	}
	fmt.Fprintf(w.out, "crate: crate could not check %s: %s\n", strings.Join(shorts(shas), " "), why)
	var out []Entry
	_ = w.r.changeQueue(func(q []Entry) ([]Entry, error) {
		for i := range q {
			if slices.Contains(shas, q[i].Sha) {
				q[i].Errors++
				if q[i].Errors >= machine.PauseAfter && h.Paused == "" {
					out = append(out, q[i])
				}
			}
		}
		return slices.DeleteFunc(q, func(e Entry) bool { return slices.ContainsFunc(out, func(o Entry) bool { return o.Sha == e.Sha }) }), nil
	})
	for _, sha := range shas {
		if !slices.ContainsFunc(out, func(e Entry) bool { return e.Sha == sha }) {
			appendTo(w.r.entryLog(sha), "crate: crate could not check it ("+why+"); it waits, and is checked again")
		}
	}
	for _, e := range out {
		w.r.verdictAs(e, "", fmt.Sprintf("error: crate could not check it %d times (%s); land it again", e.Errors, why), record.Error, failure{check: "check"})
	}
}

// firstLine is an error's first line: the note a record and a log line take.
func firstLine(err error) string {
	text, _, _ := strings.Cut(err.Error(), "\n")
	return text
}

// fill starts runs on free slots while the window has room and changes wait, each on the tip of the run ahead. A
// change that does not apply on the run ahead of it ends the fill: it and the changes behind it wait for that run.
func (w *worker) fill(q []Entry) {
	at := 0
	for _, rn := range w.runs {
		at += len(rn.changes)
	}
	waiting := q[min(at, len(q)):]
	base := w.r.main()
	if len(w.runs) > 0 {
		if w.runs[len(w.runs)-1].holds {
			return
		}
		base = w.runs[len(w.runs)-1].tip
	}
	for len(waiting) > 0 && len(w.runs) < w.window {
		slot := slices.Index(w.busy, false)
		if slot < 0 || base == "" {
			return
		}
		n := min(w.r.declarationAt(base).BatchSize(), len(waiting))
		if limit := waiting[0].Limit; limit > 0 {
			n = min(n, limit)
		}
		take := waiting[:n]
		waiting = waiting[n:]
		dir := w.r.state("runs", strconv.Itoa(slot))
		onMain := len(w.runs) == 0
		t, err := w.r.build(dir, base, onMain, take)
		if err != nil {
			// A checkout that git cannot use (a lock a killed run left, a folder gone half) is made again, once.
			fmt.Fprintf(w.out, "crate: run %d's checkout is made again: %v\n", slot, err)
			w.r.dropWorktree(dir)
			t, err = w.r.build(dir, base, onMain, take)
		}
		if err != nil {
			w.erred(shasOf(take), fmt.Errorf("crate could not make its tree: %w", err))
			return
		}
		for sha, why := range t.out {
			for _, e := range w.take([]string{sha}) {
				w.r.verdict(e, "", why, failure{})
			}
		}
		for sha, where := range t.off {
			for _, e := range w.take([]string{sha}) {
				w.r.offMain(e, where)
			}
		}
		if t.wait != "" {
			appendTo(w.r.entryLog(t.wait), "crate: "+t.why)
		}
		if len(t.in) == 0 {
			if t.wait != "" {
				// build waits only behind a change ahead, so with none in its tree, a run is ahead.
				w.runs[len(w.runs)-1].holds = true
				return
			}
			continue
		}
		ctx, cancel := context.WithCancel(w.ctx)
		rn := &run{slot: slot, changes: t.in, base: base, tip: t.tip, cancel: cancel, holds: t.wait != ""}
		w.busy[slot] = true
		w.runs = append(w.runs, rn)
		if rn.holds {
			waiting = nil
		}
		base = t.tip
		go func() {
			err := w.check(ctx, rn)
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			rn.err = err
			w.results <- rn
		}()
	}
}

// finish takes a run's result. A cancelled run only frees its slot. A failed run ends the runs behind it, as their
// trees hold its changes.
func (w *worker) finish(rn *run) {
	w.busy[rn.slot] = false
	i := slices.Index(w.runs, rn)
	if i < 0 {
		return
	}
	rn.done = true
	if rn.err != nil {
		w.cancel(i+1, "a run ahead of it failed")
	}
}

// cancel ends the runs from i on; their changes still in the queue wait again, and their logs say so.
func (w *worker) cancel(i int, why string) {
	if i >= len(w.runs) {
		return
	}
	q, _ := w.r.readQueue()
	for _, rn := range w.runs[i:] {
		if rn.done {
			continue
		}
		rn.cancel()
		for _, sha := range rn.shas() {
			if position(q, sha) >= 0 {
				appendTo(w.r.entryLog(sha), "crate: run "+strconv.Itoa(rn.slot)+" stopped: "+why+"; it is checked again")
			}
		}
	}
	w.runs = w.runs[:i]
}

// take removes the changes from the queue and gives them as they were.
func (w *worker) take(shas []string) []Entry {
	var gone []Entry
	_ = w.r.changeQueue(func(q []Entry) ([]Entry, error) {
		return slices.DeleteFunc(q, func(e Entry) bool {
			if slices.Contains(shas, e.Sha) {
				gone = append(gone, e)
				return true
			}
			return false
		}), nil
	})
	return gone
}

// mark writes into queue.json which run checks each change, and when a run first took it, when that changed.
func (w *worker) mark() {
	slots := map[string]int{}
	var key []string
	for _, rn := range w.runs {
		for _, sha := range rn.shas() {
			slots[sha] = rn.slot
			key = append(key, sha+"@"+strconv.Itoa(rn.slot))
		}
	}
	if k := strings.Join(key, " "); k != w.marked {
		w.marked = k
	} else {
		return
	}
	now := time.Now().UTC()
	_ = w.r.changeQueue(func(q []Entry) ([]Entry, error) {
		for i := range q {
			q[i].Slot = nil
			if slot, ok := slots[q[i].Sha]; ok {
				q[i].Slot = &slot
				if q[i].Started.IsZero() {
					q[i].Started = now
				}
			}
		}
		return q, nil
	})
}

func shasOf(entries []Entry) []string {
	s := make([]string, len(entries))
	for i, e := range entries {
		s[i] = e.Sha
	}
	return s
}

func shorts(shas []string) []string {
	s := make([]string, len(shas))
	for i, sha := range shas {
		s[i] = short(sha)
	}
	return s
}
