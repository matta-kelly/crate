package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/logs"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/ship"
	"github.com/matta-kelly/crate/internal/system"
)

// ErrRefused is a run that did not pass: its reason is already in its output.
var ErrRefused = errors.New("refused")

// slotSystem is the system of the queue's run slot: crate-<repo>-check-<slot>.
func (r *Repo) slotSystem(slot int) string {
	return "crate-" + r.Name() + "-check-" + strconv.Itoa(slot)
}

// postsubmitSystem is postsubmit's system: crate-<repo>-postsubmit.
func (r *Repo) postsubmitSystem() string { return "crate-" + r.Name() + "-postsubmit" }

// checkRun is the queue's check of a run: the repo's check on the run's tree, in its slot's checkout, with
// CHECK_BASE the run's base, so a check plans its sets from what the run's changes touch. Its output goes to each
// change's log, and it is a run on the record.
func (r *Repo) checkRun(ctx context.Context, rn *run) error {
	// one budget of waiting for a busy store for the whole check of the queue: its run (image, up, down), and the builds of
	// its images and artifacts after it
	ctx = busyBudget(ctx)
	changeLogs, closeLogs := r.entryLogs(rn.shas())
	defer closeLogs()
	rec := r.begin(record.LayerCheck, r.slotSystem(rn.slot), rn.tip, changeLogs)
	// a run's output has its place under the logs' root, which dazoo declares: with none, crate could not keep what this
	// run says, so it is an error of the machine (the change waits and is checked again), never a check on a change
	if err := logs.Ready(r.Name()); err != nil {
		fmt.Fprintf(changeLogs, "crate: %v\n", err)
		rec.End(record.Error, record.Detail{Changes: rn.shas(), FailedCheck: "logs", Reason: err.Error()})
		rn.failure = failure{check: "logs", reason: err.Error()}
		return err
	}
	// the run's own output, beside each change's log: the file its record names when it fails
	out := io.MultiWriter(changeLogs, rec.Output(r.outputDir()))
	fmt.Fprintf(out, "crate: run %d checks %s: %s on main %s\n", rn.slot, short(rn.tip),
		strings.Join(shorts(rn.shas()), " "), short(rn.base))
	dir := r.state("runs", strconv.Itoa(rn.slot))
	decl, err := declaration.Load(dir)
	if err != nil {
		fmt.Fprintf(out, "crate: %v\n", err)
		err = fault.Change(err)
		rec.End(record.Fail, record.Detail{Changes: rn.shas(), FailedCheck: "crate.toml", Reason: firstLine(err)})
		rn.failure = failure{check: "crate.toml", reason: firstLine(err)}
		return err
	}
	// GitHub builds and checks nothing of a repo crate serves (workflows.go)
	if err = checkWorkflows(dir, rn.base); err != nil {
		fmt.Fprintf(out, "crate: %v\n", err)
	}
	if err == nil {
		var apps []string
		apps, err = changedApps(dir, rn.base, decl)
		if err == nil {
			err = r.run(ctx, trial{kind: system.Check, name: r.slotSystem(rn.slot), dir: dir, decl: decl, apps: apps,
				limit: seconds(decl.Timeout, 900), env: []string{"CHECK_BASE=" + rn.base}, rec: rec, out: out})
		} else {
			fmt.Fprintf(out, "crate: the apps the run changed: %v\n", err)
		}
	}
	if err == nil {
		err = r.buildImages(ctx, dir, rn.base, decl, rec, out)
	}
	if err == nil {
		err = r.buildArtifacts(ctx, dir, rn.tip, decl, rec, out)
	}
	detail := record.Detail{Changes: rn.shas()}
	switch {
	case ctx.Err() != nil:
		// crate stopped it (the queue changed ahead of it): nothing was judged, so it is no fail of the change
		detail.Reason = "stopped before it ended, because the queue changed ahead of it or crate stopped; its changes are checked again"
		rec.End(record.Error, detail)
	case err == nil:
		rec.End(record.Pass, detail)
	default:
		detail.Reason = why(rec, err)
		verdict := record.Error
		if fault.IsChange(err) {
			verdict = record.Fail
		}
		rec.End(verdict, detail)
		check, _ := rec.Failure()
		if check == "" {
			check = "check"
		}
		rn.failure = failure{check: check, reason: detail.Reason}
	}
	return err
}

// builtApps is the apps a check plays: all that have an image, as a workspace runs all. One of a workspace alone, with no
// build, no publish and no Containerfile in its folder, has none.
func builtApps(dir string, decl declaration.Declaration) (apps []declaration.App) {
	for _, a := range decl.Apps {
		if a.Build == "" && a.Publish == "" {
			if _, err := os.Stat(filepath.Join(dir, a.Containerfile())); errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		apps = append(apps, a)
	}
	return apps
}

// changedApps is those of them whose inputs the commits from base to the checkout dir's HEAD touch, which a check builds;
// with no base, every one.
func changedApps(dir, base string, decl declaration.Declaration) ([]string, error) {
	var names []string
	for _, a := range builtApps(dir, decl) {
		changed := base == ""
		if !changed {
			var err error
			if changed, err = devimage.Changed(dir, base, "HEAD", a.Inputs()); err != nil {
				return nil, err
			}
		}
		if changed {
			names = append(names, a.Name)
		}
	}
	return names, nil
}

// ownSlack is how far short of its limit a change's own time may fall, and still be the change's. The ask of an ordinary
// lookup that is in flight when the limit passes (a podman call, 100 to 300 ms) is not the store's wait, and the time of
// it must not turn a real overrun into an error. A real wait of the store is at least limit.Podman, because an ask is not
// unanswered before that, so a slack well under it keeps every real wait an error: half of limit.Podman, and at most 3 s.
func ownSlack() time.Duration { return min(3*time.Second, limit.Podman()/2) }

// stoppedBy says why a run's context ended, as an error. At the end of the change's own limit, the change failed only if
// its own time reached the limit: own is the time the run took since its limit began, less the time its asks waited
// for a store that did not answer (process.Budget.Spent), because time spent waiting for a busy store is never the
// change's. A run whose own time is short of its limit was stopped by the store, and that is an error of the machine, never
// a verdict on the change. Any other stop is the caller's, and no one's fault.
func stoppedBy(ctx context.Context, kind string, limit, own time.Duration, refuse func(error) error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if own+ownSlack() < limit {
			return refuse(fmt.Errorf("the %s ran out of its time of %ds, and %ds of it went to waiting for a store that did not answer, so it had only %ds of its own: %w (%w)",
				kind, int(limit.Seconds()), int((limit - own).Seconds()), int(own.Seconds()), process.ErrNotKnown, ctx.Err()))
		}
		return refuse(fault.Change(fmt.Errorf("the %s ran past its limit of %ds, and was stopped", kind, int(limit.Seconds()))))
	}
	return ctx.Err()
}

// trial is one run of a repo's check, in a system of kind and name, made from the checkout dir, with the apps it names
// built and the others from the images their inputs made before. Up and the check together stop at limit. args are the sets
// a postsubmit gives scripts/check.sh. Each step goes on rec.
type trial struct {
	kind, name, dir string
	decl            declaration.Declaration
	apps            []string
	limit           time.Duration
	env, args       []string
	rec             *record.Run
	out             io.Writer
}

func (t trial) say(err error) error {
	fmt.Fprintf(t.out, "crate: %v\n", err)
	return err
}

// run runs a trial: the system is made as a person's workspace is (internal/system/check.go), the check runs in its tools
// member, what a passed check made is kept to ship, and the system ends. It stops at the trial's limit, or when ctx ends. Its
// error says whose fault it is (internal/fault): the change's own (its declaration, its build, its setup, its app, its
// check, its limit), or else crate's machine's.
func (r *Repo) run(ctx context.Context, t trial) error {
	// one budget of waiting for a busy store for the whole run: its image, its up and its down together (the queue's check
	// has taken it already, so the builds after the run share it; a postsubmit takes its own here)
	ctx = busyBudget(ctx)
	var err error
	if t.dir, err = filepath.EvalSymlinks(t.dir); err != nil { // a workspace is its folder's real path
		return t.say(err)
	}
	spec, err := r.specOf(ctx, t)
	if err != nil {
		return t.say(err)
	}
	s := system.New(machine.Default(), spec)
	if err := s.Hold(ctx); err != nil {
		return t.say(err)
	}
	if err := s.Image(ctx); err != nil {
		_ = s.End()
		return t.say(err)
	}
	defer func() {
		if err := s.End(); err != nil {
			_ = t.say(err)
		}
	}()
	// The dev image this check runs in goes to the registry by its hash, in the background (cache.go).
	if t.decl.Image == "dev" {
		if err := r.StartCache(); err != nil {
			fmt.Fprintf(t.out, "crate: the dev image's push did not start: %v\n", err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, t.limit)
	defer cancel()
	// The limit is the change's own (crate.toml's timeout), less the time its asks wait for a store that does not answer;
	// a stop is the caller's, and no one's fault.
	began, spent0 := time.Now(), process.BudgetOf(ctx).Spent()
	failed := func(err error) error {
		if ctx.Err() != nil {
			return stoppedBy(ctx, t.kind, t.limit, time.Since(began)-(process.BudgetOf(ctx).Spent()-spent0), t.say)
		}
		return t.say(err)
	}
	if err := s.Up(ctx); err != nil {
		return failed(err)
	}
	if err := s.Fetch(ctx, t.out); err != nil {
		return failed(err)
	}
	if err := t.check(ctx, s, failed); err != nil || t.kind != system.Check {
		return err
	}
	if err := r.keepApps(ctx, s, t, spec); err != nil {
		return t.say(err)
	}
	// A passed check packs each npm version its land would make, in the tools member that checked it (npm.go).
	if t.decl.Ship == ShipNpm {
		if err := r.packNpm(ctx, s, t.dir, t.decl, t.rec, t.out); err != nil {
			if ctx.Err() != nil {
				return failed(err)
			}
			return err // it is said already
		}
	}
	return nil
}

// specOf is the system of a trial: on the repo's image, with the bare repo to read.
func (r *Repo) specOf(ctx context.Context, t trial) (system.Spec, error) {
	image, err := imageOf(t.decl)
	if err != nil || image != "" {
		// A ref is the image as it is; the repo's own dev image is the system's step, in its slice (System.Image).
		t.rec.Step(record.Image).End(err)
	}
	if err != nil {
		return system.Spec{}, fault.Change(err)
	}
	var apps []string
	kept := map[string]string{} // of each app that no change touched, the image that a check before this one kept
	for _, a := range builtApps(t.dir, t.decl) {
		apps = append(apps, a.Name)
		if slices.Contains(t.apps, a.Name) {
			continue
		}
		hash, err := devimage.InputsHash(t.dir, "HEAD", a.Inputs())
		if err != nil {
			return system.Spec{}, err
		}
		for _, image := range []string{r.keptApp(a.Name, hash), forChecks(r.keptApp(a.Name, hash))} {
			held, err := isKept(ctx, image, t.dir, "HEAD")
			if err != nil {
				return system.Spec{}, err
			}
			if held {
				kept[a.Name] = image
				break
			}
		}
	}
	return system.Spec{Kind: t.kind, Name: t.name, Checkout: t.dir, Image: image, Mounts: []system.Mount{{Path: r.Bare}}, Env: t.env,
		Out: t.out, Record: t.rec, Apps: apps, Kept: kept}, nil
}

// commands are the four that check a repo, each a recipe of its justfile.
var commands = []string{"format", "lint", "types", "test"}

// check runs the repo's check in the system's tools member: scripts/check.sh, or, in a repo with none, the four commands.
// Each runs though one before it failed, so one run shows every fault, and the first that failed is the check's. Only a
// stop, or a podman that could not run one, ends them. failed is the error of a run that could not go on, or was stopped.
func (t trial) check(ctx context.Context, s *system.System, failed func(error) error) error {
	if info, err := os.Stat(filepath.Join(t.dir, "scripts", "check.sh")); err == nil {
		if info.Mode().Perm()&0o111 == 0 {
			return t.say(fault.Change(errors.New("scripts/check.sh is not executable")))
		}
		return t.step(ctx, s, failed, record.Check, append([]string{"scripts/check.sh"}, t.args...))
	}
	if t.decl.Postsubmit != "" {
		return t.say(fault.Change(errors.New("postsubmit names sets of scripts/check.sh, which is not there: take postsubmit out of crate.toml")))
	}
	var verdict error
	for _, name := range commands {
		err := t.step(ctx, s, failed, name, []string{"just", name})
		if verdict == nil {
			verdict = err
		}
		if ctx.Err() != nil || err != nil && !fault.IsChange(err) {
			break
		}
	}
	return verdict
}

// step runs argv in the system's tools member, as the step name, whose reason, when it fails, is what it printed.
func (t trial) step(ctx context.Context, s *system.System, failed func(error) error, name string, argv []string) error {
	step := t.rec.Step(name)
	// what it printed: the end of it, and each crate-step: line's own lines
	said := &lastLines{}
	steps := &stepWriter{out: t.out, rec: t.rec, tail: said}
	code, err := s.Run(ctx, argv, nil, nil, steps, io.MultiWriter(t.out, said))
	steps.flush()
	said.flush()
	what := strings.Join(argv, " ")
	switch {
	case ctx.Err() != nil:
		// past its limit is the change's own, and any other stop is crate's: the step says which, as the run does
		err, reason := failed(err), "stopped"
		if fault.IsChange(err) {
			reason = firstLine(err)
		}
		step.EndWith(err, reason)
		return err
	case err == nil && (code == 125 || name == record.Check && (code == 126 || code == 127)):
		// podman exec keeps 125 for its own failure, and 126 and 127 for a program that is not there or cannot run.
		// check.sh is there and executable. A just that is not there is the image's lack, and a recipe ends with 127 for a
		// program it does not find: both are the change's
		err = fmt.Errorf("podman exec exited %d: podman could not run %s", code, what)
	}
	if err != nil {
		step.End(err)
		return t.say(err)
	}
	if code != 0 {
		reason := said.whole()
		if reason == "" {
			reason = fmt.Sprintf("%s exited %d and printed nothing", what, code)
		}
		err := fault.Change(fmt.Errorf("%s exited %d", what, code))
		step.EndWith(err, reason)
		return err
	}
	step.End(nil)
	return nil
}

// keepApps keeps the image of each app that a passed check built, by the hash of the app's inputs. Once the run's commit is on
// main, so all that the image can hold is, the checks to come play the app from it, and the ship publishes it when the run
// touched the app (ship.go, forChecks). The commit is put on it here, not by the
// build: podman gives a build that it has already made of the same files, with the commit that one was made of.
func (r *Repo) keepApps(ctx context.Context, s *system.System, t trial, spec system.Spec) error {
	commit, err := work(t.dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	source, created, err := r.origin(commit)
	if err != nil {
		return err
	}
	stamp := ship.ImageFlags(ship.Annotations(source, commit, created), "")
	for _, a := range t.decl.Apps {
		if !slices.Contains(spec.Apps, a.Name) || spec.Kept[a.Name] != "" {
			continue
		}
		hash, err := devimage.InputsHash(t.dir, "HEAD", a.Inputs())
		kept := r.keptApp(a.Name, hash)
		if !slices.Contains(t.apps, a.Name) {
			kept = forChecks(kept)
		}
		if err == nil {
			err = devimage.Stamp(ctx, s.AppImage(a.Name), kept, stamp, io.Discard)
		}
		if err != nil {
			return fmt.Errorf("the check passed, but the image of %s is not kept: %w", a.Name, err)
		}
	}
	return nil
}

// stepLine is a line a check prints to report one of its own sub-steps:
// "crate-step: <name> <seconds> <pass|fail|error>[ <note>]".
var stepLine = regexp.MustCompile(`^crate-step:\s+(\S+)\s+([0-9]+(?:\.[0-9]+)?)\s+(pass|fail|error)(?:\s+(.*))?$`)

// stepWriter forwards a check's stdout to out as it comes, and puts each crate-step: line on the run's record
// (record.Run.Append) as a step of its own, so a check's sub-steps reach log.jsonl and the journal.
type stepWriter struct {
	out  io.Writer
	rec  *record.Run
	tail *lastLines // what the check printed; its lines before a crate-step: line are that step's reason when it fails. Nil for none
	buf  []byte
}

func (w *stepWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.step(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
	}
	return w.out.Write(p)
}

// flush reports a last line the check printed with no newline.
func (w *stepWriter) flush() {
	if len(w.buf) > 0 {
		w.step(string(w.buf))
		w.buf = nil
	}
}

// step records one line of the check's output when it is a crate-step: line, and ignores it otherwise.
func (w *stepWriter) step(line string) {
	line = strings.TrimSuffix(line, "\r")
	m := stepLine.FindStringSubmatch(line)
	var seconds float64
	if m != nil {
		var err error
		if seconds, err = strconv.ParseFloat(m[2], 64); err != nil {
			m = nil
		}
	}
	if m == nil {
		if w.tail != nil {
			w.tail.addLine(line)
		}
		return
	}
	reason := ""
	if w.tail != nil {
		reason = w.tail.stepped()
	}
	if m[3] != record.Pass {
		// the end of what the step printed, else its own words
		reason = first(reason, m[4], "the step printed nothing")
	}
	w.rec.Append(m[1], time.Duration(seconds*float64(time.Second)), m[3], reason)
}

// imageOf is the image the check runs in: an image ref as it is, or "" for "dev", the repo's own dev image, which the
// system puts on this machine in its slice once it holds its slot (its copy when the hash is unchanged, so warm).
func imageOf(decl declaration.Declaration) (string, error) {
	switch decl.Image {
	case "":
		return "", errors.New("crate.toml names no image")
	case "dev":
		return "", nil
	default:
		return decl.Image, nil
	}
}

// declarationAt reads crate.toml at commit in the bare repo; none gives an empty one.
func (r *Repo) declarationAt(commit string) declaration.Declaration {
	text, err := r.git("show", commit+":crate.toml")
	if err != nil {
		return declaration.Declaration{}
	}
	d, _ := declaration.Parse([]byte(text))
	return d
}

// seconds is a crate.toml count of seconds, or the default when it names none.
func seconds(value string, def int) time.Duration {
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		n = def
	}
	return time.Duration(n) * time.Second
}
