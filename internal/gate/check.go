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

// checkRun is the queue's check of a run: the repo's four commands on the run's tree, in its slot's
// checkout. Its output goes to each change's log, and it is a run on the record.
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
	if err = checkCommands(dir); err == nil {
		// GitHub builds and checks nothing of a repo crate serves (workflows.go)
		err = checkWorkflows(dir, rn.base)
	}
	if err != nil {
		fmt.Fprintf(out, "crate: %v\n", err)
	}
	if err == nil {
		var apps []string
		apps, err = changedApps(dir, rn.base, decl)
		if err == nil {
			err = r.run(ctx, trial{name: r.slotSystem(rn.slot), dir: dir, decl: decl, apps: apps,
				limit: seconds(decl.Timeout, 900), rec: rec, out: out})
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

// changedApps is those of them whose inputs the commits from base to the checkout dir's HEAD touch, which a check builds.
func changedApps(dir, base string, decl declaration.Declaration) ([]string, error) {
	var names []string
	for _, a := range builtApps(dir, decl) {
		changed, err := devimage.Changed(dir, base, "HEAD", a.Inputs())
		if err != nil {
			return nil, err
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
func stoppedBy(ctx context.Context, limit, own time.Duration, refuse func(error) error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if own+ownSlack() < limit {
			return refuse(fmt.Errorf("the check ran out of its time of %ds, and %ds of it went to waiting for a store that did not answer, so it had only %ds of its own: %w (%w)",
				int(limit.Seconds()), int((limit - own).Seconds()), int(own.Seconds()), process.ErrNotKnown, ctx.Err()))
		}
		return refuse(fault.Change(fmt.Errorf("the check ran past its limit of %ds, and was stopped", int(limit.Seconds()))))
	}
	return ctx.Err()
}

// trial is one run of a repo's check, in a system of its name, made from the checkout dir, with the apps it names
// built and the others from the images their inputs made before. Up and the check together stop at limit. Each
// step goes on rec.
type trial struct {
	name, dir string
	decl      declaration.Declaration
	apps      []string
	limit     time.Duration
	rec       *record.Run
	out       io.Writer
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
			return stoppedBy(ctx, t.limit, time.Since(began)-(process.BudgetOf(ctx).Spent()-spent0), t.say)
		}
		return t.say(err)
	}
	if err := s.Up(ctx); err != nil {
		return failed(err)
	}
	if err := s.Fetch(ctx, t.out); err != nil {
		return failed(err)
	}
	if err := t.check(ctx, s, failed); err != nil {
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
	return system.Spec{Kind: system.Check, Name: t.name, Checkout: t.dir, Image: image, Mounts: []system.Mount{{Path: r.Bare}},
		Out: t.out, Record: t.rec, Apps: apps, Kept: kept}, nil
}

// commands are the four that check a repo, each a recipe of its justfile.
var commands = []string{"format", "lint", "types", "test"}

// recipe is the first line of one of them, up to its colon: an assignment (test := "x") is none.
var recipe = regexp.MustCompile(`(?m)^@?(format|lint|types|test)([ \t][^:\n]*)?:([^=]|$)`)

// checkCommands refuses a tree that the four commands do not check alone: one with a scripts/check.sh, or whose justfile
// lacks one of them. It reads the text and runs nothing, so a change is refused before anything of it is made. A recipe that
// it takes for one of the four and just does not is refused by just itself (step).
func checkCommands(dir string) error {
	const rule = "crate checks a repo by just format, just lint, just types and just test"
	if _, err := os.Lstat(filepath.Join(dir, "scripts", "check.sh")); err == nil {
		return fault.Change(errors.New("scripts/check.sh is there, and " + rule + " alone: move each of its checks into one of them, and remove it"))
	}
	text, err := os.ReadFile(filepath.Join(dir, "justfile"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	lacks := slices.Clone(commands)
	for _, m := range recipe.FindAllSubmatch(text, -1) {
		lacks = slices.DeleteFunc(lacks, func(name string) bool { return name == string(m[1]) })
	}
	if len(lacks) > 0 {
		return fault.Change(errors.New("the justfile has no recipe for " + strings.Join(lacks, ", ") + ": " + rule + ", so write each there"))
	}
	return nil
}

// check runs the four commands in the system's tools member. Each runs though one before it failed, so one run shows every
// fault, and the first that failed is the check's. Only a stop, or a podman that could not run one, ends them. failed is the
// error of a run that could not go on, or was stopped.
func (t trial) check(ctx context.Context, s *system.System, failed func(error) error) error {
	var verdict error
	for _, name := range commands {
		err := t.step(ctx, s, failed, name)
		if verdict == nil {
			verdict = err
		}
		if ctx.Err() != nil || err != nil && !fault.IsChange(err) {
			break
		}
	}
	return verdict
}

// step runs one of them, as a step whose reason, when it fails, is what it printed.
func (t trial) step(ctx context.Context, s *system.System, failed func(error) error, name string) error {
	step := t.rec.Step(name)
	// what it printed: the end of it, and each crate-step: line's own lines
	said := &lastLines{}
	steps := &stepWriter{out: t.out, rec: t.rec, tail: said}
	code, err := s.Run(ctx, []string{"just", name}, nil, nil, steps, io.MultiWriter(t.out, said))
	steps.flush()
	said.flush()
	switch {
	case ctx.Err() != nil:
		// past its limit is the change's own, and any other stop is crate's: the step says which, as the run does
		err, reason := failed(err), "stopped"
		if fault.IsChange(err) {
			reason = firstLine(err)
		}
		step.EndWith(err, reason)
		return err
	case err == nil && code == 125:
		// podman exec keeps 125 for its own failure, and 126 and 127 for a program that is not there or cannot run.
		// A just that is not there is the image's lack, and a recipe ends with 127 for a program it does not find: both are
		// the change's
		err = fmt.Errorf("podman exec exited %d: podman could not run just %s", code, name)
	}
	if err != nil {
		step.End(err)
		return t.say(err)
	}
	if code != 0 {
		reason := said.whole()
		if reason == "" {
			reason = fmt.Sprintf("just %s exited %d and printed nothing", name, code)
		}
		err := fault.Change(fmt.Errorf("just %s exited %d", name, code))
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
