package gate

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/logs"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/secrets"
	"github.com/matta-kelly/crate/internal/state"
	"github.com/matta-kelly/crate/internal/status"
)

// The queue: the changes waiting to land on main, in order. A change is a commit, held by its ref refs/queue/<sha>
// until its verdict, so its objects stay. Its state is in queue.json, which only a holder of queue.lock writes. A
// change that lands is kept as refs/landed/<sha>, at the main commit it landed as: the verdict a client reads, since
// main may hold the change as commits of its own.

// Entry is one change in the queue.
type Entry struct {
	Sha     string    `json:"sha"`
	At      time.Time `json:"at"`               // when it entered
	Started time.Time `json:"started,omitzero"` // when a run first took it
	Limit   int       `json:"limit,omitempty"`  // the most changes it may be checked with, after a bisect; 0 for the repo's batch
	Slot    *int      `json:"slot,omitempty"`   // the run checking it now; none while it waits
	Errors  int       `json:"errors,omitempty"` // the runs of it that crate could not check (an error, not a fail)
	Branch  string    `json:"branch,omitempty"` // the branch on the repo's GitHub copy it came from, by the intake
}

// The two shapes of a change's last line: its verdict.
const (
	landedPrefix    = "crate: landed "
	notLandedPrefix = "crate: not landed: "
)

func queueRef(sha string) string { return "refs/queue/" + sha }

func landedRef(sha string) string { return "refs/landed/" + sha }

func (r *Repo) entryLog(sha string) string {
	// a change that entered before the logs had a root of their own keeps its log where it began
	if old := r.state("queue", sha+".log"); fileExists(old) {
		return old
	}
	return filepath.Join(r.outputDir(), "land-"+sha+".log")
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// readQueue reads queue.json; none is an empty queue.
func (r *Repo) readQueue() ([]Entry, error) {
	data, err := os.ReadFile(r.state("queue.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var q []Entry
	if err := json.Unmarshal(data, &q); err != nil {
		return nil, fmt.Errorf("%s: %w", r.state("queue.json"), err)
	}
	return q, nil
}

// changeQueue changes the queue under queue.lock and writes it back whole, by a rename, so a reader never sees half.
func (r *Repo) changeQueue(change func([]Entry) ([]Entry, error)) error {
	unlock, err := r.lock("queue.lock")
	if err != nil {
		return err
	}
	defer unlock()
	q, err := r.readQueue()
	if err != nil {
		return err
	}
	if q, err = change(q); err != nil {
		return err
	}
	data, err := json.MarshalIndent(q, "", "  ")
	if err != nil {
		return err
	}
	if err := state.Write(r.state("queue.json"), append(data, '\n')); err != nil {
		return err
	}
	r.tellQueue(q)
	return nil
}

func position(q []Entry, sha string) int {
	return slices.IndexFunc(q, func(e Entry) bool { return e.Sha == sha })
}

// enter puts sha at the back of the queue, and says its place, from 1. Its ref must hold it already. A change in the
// queue already keeps its place. branch is the one on the repo's GitHub copy that it is from, "" for none.
func (r *Repo) enter(sha, branch string) (int, error) {
	return r.put(Entry{Sha: sha, At: time.Now().UTC(), Branch: branch}, logs.Create)
}

// put is enter for the entry e, whose log makeLog makes.
func (r *Repo) put(e Entry, makeLog func(path string) error) (int, error) {
	if err := os.MkdirAll(r.state("queue"), 0o755); err != nil {
		return 0, err
	}
	// the change's log is in the logs' folder: the door refused a push that has no place for one (Admit)
	if err := logs.Ready(r.Name()); err != nil {
		return 0, err
	}
	place := 0
	err := r.changeQueue(func(q []Entry) ([]Entry, error) {
		if i := position(q, e.Sha); i >= 0 {
			place = i + 1
			return q, nil
		}
		if err := makeLog(r.entryLog(e.Sha)); err != nil {
			return nil, err
		}
		place = len(q) + 1
		return append(q, e), nil
	})
	return place, err
}

// Jump puts a change already in the queue first, to be checked alone. Every run starts again behind it.
func (r *Repo) Jump(sha string) error {
	return r.changeQueue(func(q []Entry) ([]Entry, error) {
		i := position(q, sha)
		if i < 0 {
			return nil, fmt.Errorf("%s is not in the queue", short(sha))
		}
		e := q[i]
		e.Limit = 1
		return append([]Entry{e}, slices.Delete(q, i, i+1)...), nil
	})
}

// Leave takes sha out of the queue with no land: its verdict says why.
func (r *Repo) Leave(sha, why string) error {
	var gone *Entry
	err := r.changeQueue(func(q []Entry) ([]Entry, error) {
		if i := position(q, sha); i >= 0 {
			e := q[i]
			gone = &e
			q = slices.Delete(q, i, i+1)
		}
		return q, nil
	})
	if err != nil || gone == nil {
		return err
	}
	r.verdict(*gone, "", why, failure{})
	return nil
}

// verdict ends a change: landed as the main commit as, or not landed for why when as is "". Its last line, its ref
// gone (refs/landed/<sha> at as when it landed, first, so a client never sees neither), and its land run on the
// record: the wait from entering to its first run, and the whole of it. A change from the intake gets it as crate's
// commit status on GitHub.
func (r *Repo) verdict(e Entry, as, why string, f failure) { r.verdictAs(e, as, why, record.Fail, f) }

// offMain ends a change that does not apply on main, where says where (the files). A person's change is wrong: it
// fails, and its pusher rebases it. A change from the intake is stale: its update bot made it from an older main, as a
// bot that reads main once for a pass does when an earlier head of the same branch lands during the pass. crate never
// resolves the conflict, as a merge queue never does: it says the event stale with the repo, so the bot's runner can
// ask it to make the branch again from the new main at once.
func (r *Repo) offMain(e Entry, where string) {
	if e.Branch == "" {
		r.verdict(e, "", "it does not apply on main"+where+"; rebase onto server/main and land again", failure{})
		return
	}
	r.verdictAs(e, "", "stale: it does not apply on main"+where+"; its bot makes "+e.Branch+" again from the new main", record.Stale, failure{})
	r.event(EventStale, e.Sha)
}

// failure is what a failed check says of itself: the step that failed and why. The land run that it ended says it
// too, so a change that did not land is explained by the check's own output, not only by "its check failed".
type failure struct{ check, reason string }

// verdictAs is verdict with the verdict a change that does not land records: a fail, an error when crate could not
// check it, or stale (offMain). The land run's log_ref is the change's own log: its output from entering the queue
// to its verdict.
func (r *Repo) verdictAs(e Entry, as, why, failed string, f failure) {
	line, verdict, detail := notLandedPrefix+why, failed, record.Detail{
		FailedCheck: f.check, Reason: f.reason, LogRef: record.Ref(r.entryLog(e.Sha))}
	if detail.Reason == "" {
		detail.Reason = why
	}
	if as != "" {
		_, _ = r.git("update-ref", landedRef(e.Sha), as)
		line, verdict, detail = landedPrefix+short(e.Sha)+" as "+short(as), record.Pass, record.Detail{Landed: as}
	}
	if as == "" && f.reason != "" {
		appendTo(r.entryLog(e.Sha), failedPrefix+f.check+": "+strings.Join(strings.Fields(f.reason), " "))
	}
	appendTo(r.entryLog(e.Sha), line)
	_, _ = r.git("update-ref", "-d", queueRef(e.Sha))
	path := r.state("log.jsonl")
	run := record.Line{Run: record.ID(), Layer: record.LayerLand, Repo: r.Name(), Commit: e.Sha}
	if !e.Started.IsZero() {
		record.Append(path, run, record.Wait, e.Started.Sub(e.At), record.Pass, record.Detail{})
	}
	record.Append(path, run, record.Total, time.Since(e.At), verdict, detail)
	state := status.Failure
	switch {
	case as != "":
		state = status.Success
	case failed == record.Error:
		state = status.Error
	}
	r.report(e, state, strings.TrimPrefix(line, "crate: "))
}

// Wait prints the change's output as it comes, until its verdict, and says whether it landed. While it waits, it
// starts the repo's worker when none runs, so a worker that stopped does not leave it waiting. It starts the worker alone: a
// publish that failed is tried again by the next push, main or crate apply, and not every few seconds by each who waits.
func (r *Repo) Wait(sha string, out io.Writer) (bool, error) {
	f, err := os.Open(r.entryLog(sha))
	if err != nil {
		return false, err
	}
	defer f.Close()
	read := bufio.NewReader(f)
	var partial strings.Builder
	checked := time.Now()
	var told time.Time // the pause Wait last told of
	for {
		chunk, err := read.ReadString('\n')
		partial.WriteString(chunk)
		if err == nil {
			line := partial.String()
			partial.Reset()
			fmt.Fprint(out, line)
			switch {
			case strings.HasPrefix(line, landedPrefix):
				return true, nil
			case strings.HasPrefix(line, notLandedPrefix):
				return false, nil
			}
			continue
		}
		if !errors.Is(err, io.EOF) {
			return false, err
		}
		if time.Since(checked) > 5*time.Second {
			checked = time.Now()
			state, err := r.startWorker()
			if err != nil {
				return false, fmt.Errorf("its worker did not start: %w", err)
			}
			if state == WorkerPaused {
				if h, err := machine.ReadHealth(); err == nil && h.Paused != "" && !h.Since.Equal(told) {
					told = h.Since
					fmt.Fprintf(out, "crate: the machine is paused: %s. Your change waits, and is checked when crate apply finds the machine well\n", h.Paused)
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Queue writes the queue as a person reads it: each change in order, what it is doing and for how long.
func (r *Repo) Queue(out io.Writer) error {
	q, err := r.readQueue()
	if err != nil {
		return err
	}
	if h, err := machine.ReadHealth(); err == nil && h.Paused != "" {
		fmt.Fprintf(out, "the machine is paused since %s: %s\n", since(h.Since), h.Paused)
	}
	if len(q) == 0 {
		fmt.Fprintln(out, "the queue is empty")
		return nil
	}
	for i, e := range q {
		what := "waiting " + since(e.At)
		if e.Slot != nil {
			what = fmt.Sprintf("checking in run %d, %s in all", *e.Slot, since(e.At))
		}
		subject, _ := r.git("log", "-1", "--format=%s", e.Sha)
		fmt.Fprintf(out, "%d  %s  %s  %s\n", i+1, short(e.Sha), what, subject)
	}
	return nil
}

// appendTo adds a line to a change's log, with no value crate holds as a secret in it.
func appendTo(path, text string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, secrets.MaskString(text))
}

func since(t time.Time) string { return time.Since(t).Round(time.Second).String() }

// Resolve is the full sha of a change in the queue, from its sha or a prefix of it.
func (r *Repo) Resolve(prefix string) (string, error) {
	q, err := r.readQueue()
	if err != nil {
		return "", err
	}
	var found []string
	for _, e := range q {
		if strings.HasPrefix(e.Sha, prefix) {
			found = append(found, e.Sha)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("no change in the queue is %s", prefix)
	default:
		return "", fmt.Errorf("%s names %d changes in the queue: give more of it", prefix, len(found))
	}
}

// entryLogs is one writer to the logs of the changes, and the func that closes them. A log it cannot open is skipped.
func (r *Repo) entryLogs(shas []string) (io.Writer, func()) {
	var files []*os.File
	var masks []*secrets.Writer
	var writers []io.Writer
	for _, sha := range shas {
		if f, err := os.OpenFile(r.entryLog(sha), os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			files = append(files, f)
			m := secrets.Mask(f) // no value crate holds as a secret reaches a change's log
			masks = append(masks, m)
			writers = append(writers, m)
		}
	}
	return io.MultiWriter(writers...), func() {
		for _, m := range masks {
			_ = m.Close()
		}
		for _, f := range files {
			f.Close()
		}
	}
}

// Waiting is the queue's depth, and how long its oldest change has been in it at now. crate apply prints both for
// each repo whose queue holds a change, so a queue that stops moving shows as a wait that grows.
func (r *Repo) Waiting(now time.Time) (depth int, oldest time.Duration, err error) {
	q, err := r.readQueue()
	if err != nil {
		return 0, 0, err
	}
	for _, e := range q {
		if age := now.Sub(e.At); age > oldest {
			oldest = age
		}
	}
	return len(q), oldest, nil
}
