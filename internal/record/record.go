// Package record keeps crate's record: one JSON line for each step of a run, appended to a file as the step ends,
// and one total line when the run ends. A run is one thing crate does to a system or a repo: a check, a change's
// land through the queue, a postsubmit, a person's up, a mirror or a release. The gate's record is
// <bare>/crate/log.jsonl, each line also in the system journal (Journal); a person's is
// $XDG_STATE_HOME/crate/log.jsonl. The record never fails a run: a line it cannot write is dropped.
//
// A line is the drivetrain's change_event, version 1. crate is the one source of its contract: change-event.schema.json,
// a JSON Schema, beside this file and embedded in the binary (Schema). Line is the emitter's side of it: one vocabulary,
// no mapping layer. The tests check every kind of line crate writes against it; a release ships it in its install
// (share/change-event.schema.json), and crate gives it to every check and workspace it runs (SchemaPath, SchemaEnv), so
// the other emitters' tests and the readers of the record read it from crate, and no repo keeps a copy.
package record

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/logs"
	"github.com/matta-kelly/crate/internal/secrets"
	"github.com/matta-kelly/crate/internal/state"
)

// Schema is the change_event contract, version 1: a JSON Schema, 2020-12.
//
//go:embed change-event.schema.json
var Schema []byte

// SchemaPath is where a check's or a workspace's tools member reads the contract, read-only, and SchemaEnv the
// variable that names that path.
const (
	SchemaPath = "/run/crate/change-event.schema.json"
	SchemaEnv  = "CRATE_CHANGE_EVENT_SCHEMA"
)

// SchemaVersion is the version of the change_event contract a line follows, and Source is the emitter's name in it.
const (
	SchemaVersion = 1
	Source        = "crate"
)

// The layers: what gave a line's verdict, the kind of its run. Each belongs to one event (events).
const (
	LayerIntake     = "intake"     // a head from the update bot entering the queue
	LayerCheck      = "check"      // the queue's check of a run
	LayerLand       = "land"       // a change's whole way through the queue, to its verdict
	LayerPostsubmit = "postsubmit" // the slow sets on a new main
	LayerRelease    = "release"    // a version tag, an app's publish, or an npm version's GitHub release
	LayerArtifact   = "artifact"   // a declared artifact's publish
	LayerMirror     = "mirror"     // the copy of main to GitHub
	LayerCache      = "cache"      // the dev image's push
	LayerImage      = "image"      // a declared image's publish (the image it ships, as an artifact's)
	LayerStatus     = "status"     // a commit status posted on GitHub
	LayerWork       = "work"       // a person's up
	LayerAttempt    = "attempt"    // a person's up of an attempt
)

// The events: the hop of a change a line belongs to; operation is crate's own work, not a hop.
const (
	EventPublished = "published"
	EventProposed  = "proposed"
	EventLanded    = "landed"
	EventOperation = "operation"
)

// events is each layer's event. A person's up is no hop of a change.
var events = map[string]string{
	LayerIntake: EventProposed, LayerCheck: EventLanded, LayerLand: EventLanded, LayerPostsubmit: EventLanded,
	LayerRelease: EventPublished, LayerArtifact: EventPublished, LayerImage: EventPublished,
	LayerMirror: EventOperation, LayerCache: EventOperation, LayerStatus: EventOperation,
	LayerWork: EventOperation, LayerAttempt: EventOperation,
}

// The steps of a run, in the order a run takes them. A step that does not run writes no line.
const (
	Wait     = "wait"      // a change's time in the queue before a run took it
	Hold     = "hold"      // the wait for the system's slot on its machine
	Image    = "image"     // the dev image on this machine
	Services = "services"  // the network and each service's pod
	Tools    = "tools"     // the tools member, made or started
	Setup    = "setup"     // [tools] setup, on a new tools member only
	Build    = "build"     // an app's built image, for a check or postsubmit; its line's app is the app's name
	App      = "app"       // an app, started until healthy; its line's app is the app's name
	Check    = "check"     // scripts/check.sh
	Revert   = "revert"    // postsubmit's revert of a red main
	Artifact = "artifact"  // a declared artifact, built with its version, or kept from its check
	Pack     = "pack"      // a package packed with its version (npm pack), in a check, for ship = "npm"
	Attach   = "attach"    // a version's packed package put on its tag's GitHub release, which publishes it
	Push     = "push"      // an image sent to the registry: an app's, where its [[apps]] publish names, or a dev image
	RunFiles = "run files" // its run files, stamped and pushed beside it
	Point    = "point"     // the dev image's :main moved to the green main's
	Held     = "held"      // the dev images this machine holds, asked of its store by name, for the cache to push
	Total    = "total"     // the whole run; its verdict is the run's
)

// The verdicts of a step, and of a run. A fail is the change's own: it is wrong. A run that crate could not do (its
// machine failed, not the change) is an error, never a fail.
const (
	Pass  = "pass"
	Fail  = "fail"
	Error = "error"
)

// VerdictOf is the verdict of a failure: a fail when err is marked as the change's own (internal/fault), an error for
// any other, so crate's own machinery (a podman or git call that fails or times out, a registry that does not answer,
// the cache, a slot, the machine) never reads as a verdict on a change.
func VerdictOf(err error) string {
	if fault.IsChange(err) {
		return Fail
	}
	return Error
}

// versionTag is a version tag's prefix: v before the first digit, alone or after a package's folder (crate-v8.1.1).
var versionTag = regexp.MustCompile(`(^|-)v([0-9].*)$`)

// PinVersion is a version as a pin names it: a tag without its v (v0.9.24 is 0.9.24, tools-v1.2 is 1.2). A version
// that is no tag (a build number) stays as it is. Every line has its version by this, so the lines of one version (the
// release's, the artifact's, a node's pin) join exactly.
func PinVersion(version string) string {
	if m := versionTag.FindStringSubmatch(version); m != nil {
		return m[2]
	}
	return version
}

// ReasonMax is the most characters of a reason (the contract's maxLength).
const ReasonMax = 500

// Line is one line of the record: a change_event, version 1.
type Line struct {
	SchemaVersion int      `json:"schema_version"`
	Ts            string   `json:"ts"`
	ObservedAt    string   `json:"observed_at,omitempty"` // when a watcher saw the event, where that differs from ts; crate's own lines have none
	Source        string   `json:"source"`
	Event         string   `json:"event"`
	Layer         string   `json:"layer"`
	Run           string   `json:"run"`
	Repo          string   `json:"repo,omitempty"`
	System        string   `json:"system,omitempty"`
	Commit        string   `json:"commit,omitempty"`
	Landed        string   `json:"landed,omitempty"`
	Changes       []string `json:"changes,omitempty"`
	App           string   `json:"app,omitempty"`
	Version       string   `json:"version,omitempty"`
	Ref           string   `json:"ref,omitempty"`
	Branch        string   `json:"branch,omitempty"`
	Step          string   `json:"step"`
	DurationS     float64  `json:"duration_s"`
	Verdict       string   `json:"verdict"`
	FailedCheck   string   `json:"failed_check,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	LogRef        string   `json:"log_ref,omitempty"`
}

// Detail is what a run's total line says beyond its base. A run that fails or errs gets its failed_check, reason and
// log_ref from its failing step and its output file when the caller gives none. A run that passes has a reason only when it
// did less than everything: what did not run, and why.
type Detail struct {
	Landed      string   // a land that passed: main's sha the pushed commit became
	Changes     []string // a check: the pushed shas its candidate holds
	App         string
	Version     string
	Ref         string
	Branch      string
	FailedCheck string
	Reason      string
	LogRef      string
}

// Run is one run, being recorded. A nil Run records nothing, so a caller with no record needs no stand-in.
type Run struct {
	path    string
	out     io.Writer
	base    Line
	start   time.Time
	mu      sync.Mutex
	done    []Line // the run's steps, for its summary
	failing []Line // the lines that failed or erred, in the order they ended: the run's steps, and a check's own
	log     *logFile
	ended   bool
}

// Start begins a run that appends to path, and prints its summary to out when it ends; a nil out prints none.
// base gives the run's layer, repo, system and commit.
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

// Output is where the run's own output goes: a file of this run alone, <dir>/<layer>-<run id>.log, made when the run
// first writes to it. A run that fails or errs names it as its log_ref. A nil Run gives a writer that drops what it is
// given.
func (r *Run) Output(dir string) io.Writer {
	if r == nil {
		return io.Discard
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.log == nil {
		r.log = &logFile{path: filepath.Join(dir, r.base.Layer+"-"+r.base.Run+".log")}
	}
	return r.log
}

// OutputPath is the path of the run's output file (Output): "" when the run has none.
func (r *Run) OutputPath() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.log == nil {
		return ""
	}
	return r.log.path
}

// Step is one step of a run, timed from its start.
type Step struct {
	run   *Run
	name  string
	app   string
	start time.Time
}

// Step starts the named step.
func (r *Run) Step(name string) *Step {
	if r == nil {
		return nil
	}
	return &Step{run: r, name: name, start: time.Now()}
}

// For names the app the step is of: an app's build, or its start.
func (s *Step) For(app string) *Step {
	if s != nil {
		s.app = app
	}
	return s
}

// End writes the step's line: pass when err is nil, else fail (the change's own failure) or error (any other) with err
// as its reason.
func (s *Step) End(err error) { s.EndWith(err, "") }

// EndWith is End with reason as a failed step's reason, in place of err's text, when it is not "".
func (s *Step) EndWith(err error, reason string) {
	if s == nil {
		return
	}
	verdict := Pass
	if err != nil {
		verdict = VerdictOf(err)
		if reason == "" {
			reason = err.Error()
		}
	}
	line := s.run.line(s.name, time.Since(s.start), verdict, reason)
	line.App = s.app
	s.run.keep(line, true)
	appendLine(s.run.path, line)
}

// End writes the run's total line and prints its summary. A second End does nothing. A run that fails or errs says
// what failed (failed_check), why (reason) and where its output is (log_ref): the detail's, else the run's first
// failing line (a test: step before a crate step) and its output file.
func (r *Run) End(verdict string, d Detail) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.ended {
		r.mu.Unlock()
		return
	}
	r.ended = true
	failing := append([]Line(nil), r.failing...)
	log := r.log
	r.mu.Unlock()
	line := r.line(Total, time.Since(r.start), verdict, d.Reason)
	line.Landed, line.Changes, line.App, line.Version, line.Ref, line.Branch = d.Landed, d.Changes, d.App, PinVersion(d.Version), d.Ref, d.Branch
	line.Reason = Clip(d.Reason)
	if verdict != Pass {
		pick := firstFailing(failing)
		line.FailedCheck = first(d.FailedCheck, pick.Step, r.base.Layer)
		line.Reason = Clip(first(d.Reason, pick.Reason, "crate did not say why it ended: "+verdict))
		line.LogRef = d.LogRef
		if line.LogRef == "" && log != nil {
			// a run that wrote nothing still has its file, with its reason in it
			log.ensure("crate: " + line.Reason + "\n")
			line.LogRef = Ref(log.path) // the contract asks for it: on a machine with no logs' folder it names a file never made
		}
	}
	r.mu.Lock()
	steps := append([]Line(nil), r.done...)
	r.mu.Unlock()
	appendLine(r.path, line)
	summary := Summary(append(steps, line))
	if r.out != nil {
		fmt.Fprintln(r.out, summary)
	}
	if log != nil {
		fmt.Fprintln(log, summary)
		log.close()
	}
}

// Failure is the step that failed first, and why: the first test: step before any other. It is "" and "" while no step of
// the run has failed.
func (r *Run) Failure() (check, reason string) {
	if r == nil {
		return "", ""
	}
	r.mu.Lock()
	failing := append([]Line(nil), r.failing...)
	r.mu.Unlock()
	pick := firstFailing(failing)
	return pick.Step, pick.Reason
}

// firstFailing is the line that says what failed: the first test: step that failed, else the first line that did.
func firstFailing(lines []Line) Line {
	for _, l := range lines {
		if strings.HasPrefix(l.Step, "test:") {
			return l
		}
	}
	if len(lines) > 0 {
		return lines[0]
	}
	return Line{}
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// line is one line of the run: its base, with the step's name, its duration, its verdict and, for a failure, reason.
func (r *Run) line(step string, d time.Duration, verdict, reason string) Line {
	r.mu.Lock()
	line := r.base
	r.mu.Unlock()
	stamp(&line)
	line.Step = step
	line.DurationS = math.Round(d.Seconds()*10) / 10
	line.Verdict = verdict
	if verdict != Pass {
		line.Reason = Clip(reason)
	}
	return line
}

// stamp sets what every line has: the contract's version, its source, its event from its layer, and the time.
func stamp(l *Line) {
	l.SchemaVersion = SchemaVersion
	l.Source = Source
	l.Event = events[l.Layer]
	l.Ts = time.Now().UTC().Format(time.RFC3339)
}

// keep holds a line the run has written: a step (done, for the summary) and a failure (for the total).
func (r *Run) keep(line Line, step bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if step {
		r.done = append(r.done, line)
	}
	if line.Verdict != Pass {
		r.failing = append(r.failing, line)
	}
}

// Append writes one step of a run that the run did not start or time itself: its name, how long it took, its verdict
// and, for a failure, its reason. A check reports its own sub-steps this way (a crate-step: line on its output), so
// they reach the run's log and the journal (Journal) without joining the run's summary. A nil Run records nothing.
func (r *Run) Append(step string, d time.Duration, verdict, reason string) {
	if r == nil {
		return
	}
	line := r.line(step, d, verdict, reason)
	r.keep(line, false)
	appendLine(r.path, line)
}

// Append writes one line of a run that is not timed as it goes: its step, how long it took, its verdict and detail.
// The queue writes a change's land run this way, at its verdict. Lines of one run share its Run, from ID. A failure
// names its failed_check, reason and log_ref in the detail.
func Append(path string, run Line, step string, d time.Duration, verdict string, detail Detail) {
	stamp(&run)
	run.Step, run.Verdict = step, verdict
	run.DurationS = math.Round(d.Seconds()*10) / 10
	run.Landed, run.Changes, run.App, run.Version, run.Ref, run.Branch = detail.Landed, detail.Changes, detail.App, PinVersion(detail.Version), detail.Ref, detail.Branch
	run.Reason = Clip(detail.Reason)
	if verdict != Pass {
		run.FailedCheck = first(detail.FailedCheck, run.Layer)
		run.Reason = Clip(first(detail.Reason, "crate did not say why it ended: "+verdict))
		run.LogRef = detail.LogRef
	}
	appendLine(path, run)
}

// Summary is a run's lines as one line of output, in the order the steps ended:
// "crate: hold 0s, image 2s, setup 61s (fail); total 63s, fail".
func Summary(lines []Line) string {
	var steps []string
	total := ""
	for _, l := range lines {
		text := fmt.Sprintf("%s %ds", l.Step, int(math.Round(l.DurationS)))
		if l.Step == Total {
			total = text + ", " + l.Verdict
			continue
		}
		if l.Verdict != Pass {
			text += " (" + l.Verdict + ")"
		} else if l.App != "" {
			text += " (" + l.App + ")"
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

// Clip is s on one line, at most ReasonMax characters: its start, then "...", when it is longer.
func Clip(s string) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(strings.TrimSpace(s), "\n", " | ")), " ")
	runes := []rune(s)
	if len(runes) <= ReasonMax {
		return s
	}
	return string(runes[:ReasonMax-3]) + "..."
}

// Ref is the log_ref of a file on this node: "<node>:<absolute path>".
func Ref(path string) string {
	host, _ := os.Hostname()
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return host + ":" + path
}

// logFile is a run's output file, made when it is first written to.
type logFile struct {
	path    string
	mu      sync.Mutex
	f       *os.File
	w       *secrets.Writer // f, through the mask: no value crate holds as a secret reaches a run's output
	written bool
}

func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		f, err := logs.Open(l.path) // its folder and its mode and group are the logs' (internal/logs)
		if err != nil {
			return len(p), nil // the record never fails a run
		}
		l.f, l.w = f, secrets.Mask(f)
	}
	l.written = true
	return l.w.Write(p)
}

// close closes the file: a run writes to it no more.
func (l *logFile) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		_ = l.w.Close()
		l.f.Close()
		l.f, l.w = nil, nil
	}
}

// ensure writes text when nothing was written to the file yet, so the file of a failed run exists and says why.
func (l *logFile) ensure(text string) {
	l.mu.Lock()
	written := l.written
	l.mu.Unlock()
	if !written {
		_, _ = l.Write([]byte(text))
	}
}

// Person is a person's record file: $XDG_STATE_HOME/crate/log.jsonl, ~/.local/state when it is unset.
func Person() string {
	base, err := state.Home()
	if err != nil {
		return ""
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
	data = []byte(secrets.MaskString(string(data))) // a reason is text from a tool: no value crate holds as a secret in it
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

// ID is a new run's id: 8 random hex.
func ID() string { return id() }

func id() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
