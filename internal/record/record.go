// Package record keeps crate's record: one JSON line for each step of a run, appended to a file as the step ends,
// and one total line when the run ends. A run is one thing crate does to a system or a repo: a check, a change's
// land through the queue, a postsubmit, a person's up, a mirror or a release. The gate's record is
// <bare>/crate/log.jsonl, each line also in the system journal (Journal); a person's is
// $XDG_STATE_HOME/crate/log.jsonl. The record never fails a run: a line it cannot write is dropped.
package record

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The steps of a run, in the order a run takes them. A step that does not run writes no line.
const (
	Wait     = "wait"      // a change's time in the queue before a run took it
	Hold     = "hold"      // the wait for the system's slot on its machine
	Image    = "image"     // the dev image on this machine; its note says stored, pulled or built
	Services = "services"  // the network and each service's pod
	Tools    = "tools"     // the tools member, made or started
	Setup    = "setup"     // [tools] setup, on a new tools member only
	Build    = "build"     // an app's built image, for a check or postsubmit; its note is the app's name
	App      = "app"       // an app, started until healthy; its note is the app's name
	Check    = "check"     // scripts/check.sh
	Revert   = "revert"    // postsubmit's revert of a red main
	Artifact = "artifact"  // a declared artifact, built with its version, or kept from its check
	Pack     = "pack"      // a package packed with its version (npm pack), in a check, for ship = "npm"
	Attach   = "attach"    // a version's packed package put on its tag's GitHub release, which publishes it
	Push     = "push"      // an image sent to the registry: an app's, where its [[apps]] publish names, or a dev image
	RunFiles = "run files" // its run files, stamped and pushed beside it
	Point    = "point"     // the dev image's :main moved to the green main's
	Total    = "total"     // the whole run; its result is the run's
)

// The results of a step, and of a run. A run that crate could not do (its machine failed, not the change) is an
// error, never a fail.
const (
	Pass  = "pass"
	Fail  = "fail"
	Error = "error"
)

// Line is one line of the record.
type Line struct {
	At      string  `json:"at"`
	Run     string  `json:"run"`
	Kind    string  `json:"kind"`
	Repo    string  `json:"repo,omitempty"`
	System  string  `json:"system,omitempty"`
	Commit  string  `json:"commit,omitempty"`
	Step    string  `json:"step"`
	Seconds float64 `json:"seconds"`
	Result  string  `json:"result"`
	Note    string  `json:"note,omitempty"`
}

// Run is one run, being recorded. A nil Run records nothing, so a caller with no record needs no stand-in.
type Run struct {
	path  string
	out   io.Writer
	base  Line
	start time.Time
	mu    sync.Mutex
	done  []Line
	ended bool
}

// Start begins a run that appends to path, and prints its summary to out when it ends; a nil out prints none.
// base gives the run's kind, repo, system and commit.
func Start(path string, out io.Writer, base Line) *Run {
	base.Run = id()
	return &Run{path: path, out: out, base: base, start: time.Now()}
}

// SetCommit names the commit the run is on, once it is known.
func (r *Run) SetCommit(commit string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.base.Commit = commit
	r.mu.Unlock()
}

// Step is one step of a run, timed from its start.
type Step struct {
	run   *Run
	name  string
	start time.Time
}

// Step starts the named step.
func (r *Run) Step(name string) *Step {
	if r == nil {
		return nil
	}
	return &Step{run: r, name: name, start: time.Now()}
}

// End writes the step's line: pass when err is nil, else fail with err as its note when note is "".
func (s *Step) End(err error, note string) {
	if s == nil {
		return
	}
	result := Pass
	if err != nil {
		result = Fail
		if note == "" {
			note = err.Error()
		}
	}
	s.run.write(s.name, time.Since(s.start), result, note)
}

// End writes the run's total line and prints its summary. A second End does nothing.
func (r *Run) End(result, note string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.ended {
		r.mu.Unlock()
		return
	}
	r.ended = true
	r.mu.Unlock()
	line := r.write(Total, time.Since(r.start), result, note)
	if r.out != nil {
		fmt.Fprintln(r.out, Summary(append(r.steps(), line)))
	}
}

func (r *Run) steps() []Line {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Line(nil), r.done...)
}

// line is one line of the run: its base, with the step's name, its duration, result and note.
func (r *Run) line(step string, d time.Duration, result, note string) Line {
	r.mu.Lock()
	line := r.base
	r.mu.Unlock()
	line.At = time.Now().UTC().Format(time.RFC3339)
	line.Step = step
	line.Seconds = math.Round(d.Seconds()*10) / 10
	line.Result = result
	line.Note = firstLine(note)
	return line
}

func (r *Run) write(step string, d time.Duration, result, note string) Line {
	line := r.line(step, d, result, note)
	if step != Total {
		r.mu.Lock()
		r.done = append(r.done, line)
		r.mu.Unlock()
	}
	appendLine(r.path, line)
	return line
}

// Append writes one step of a run that the run did not start or time itself: its name, how long it took, its result
// and note. A check reports its own sub-steps this way (a crate-step: line on its output), so they reach the run's
// log and the journal (Journal) without joining the run's summary. A nil Run records nothing.
func (r *Run) Append(step string, d time.Duration, result, note string) {
	if r == nil {
		return
	}
	appendLine(r.path, r.line(step, d, result, note))
}

// Append writes one line of a run that is not timed as it goes: its step, how long it took, its result and note.
// The queue writes a change's land run this way, at its verdict. Lines of one run share its Run, from ID.
func Append(path string, run Line, step string, d time.Duration, result, note string) {
	run.At = time.Now().UTC().Format(time.RFC3339)
	run.Step, run.Result, run.Note = step, result, firstLine(note)
	run.Seconds = math.Round(d.Seconds()*10) / 10
	appendLine(path, run)
}

// Summary is a run's lines as one line of output, in the order the steps ended:
// "crate: hold 0s, image 2s (stored), setup 61s (fail); total 63s, fail".
func Summary(lines []Line) string {
	var steps []string
	total := ""
	for _, l := range lines {
		text := fmt.Sprintf("%s %ds", l.Step, int(math.Round(l.Seconds)))
		if l.Step == Total {
			total = text + ", " + l.Result
			continue
		}
		if l.Result == Fail {
			text += " (fail)"
		} else if l.Note != "" {
			text += " (" + l.Note + ")"
		}
		steps = append(steps, text)
	}
	out := "crate: " + strings.Join(steps, ", ")
	if total != "" {
		if len(steps) > 0 {
			out += "; "
		}
		out += total
	}
	return out
}

// Person is a person's record file: $XDG_STATE_HOME/crate/log.jsonl, ~/.local/state when it is unset.
func Person() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "crate", "log.jsonl")
}

// appendLine writes the line as one append, so two runs on one file never mix their lines. A path of "" writes
// nothing.
func appendLine(path string, line Line) {
	if path == "" {
		return
	}
	data, err := json.Marshal(line)
	if err != nil {
		return
	}
	if Journal {
		toJournal(data)
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(data, '\n'))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

// ID is a new run's id: 8 random hex.
func ID() string { return id() }

func id() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
