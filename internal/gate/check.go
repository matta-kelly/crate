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
	"github.com/matta-kelly/crate/internal/member"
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
	decl, err := readDeclaration(dir)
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
			err = r.run(ctx, rec, system.Check, r.slotSystem(rn.slot), dir, decl, apps, seconds(decl.Timeout, 900),
				[]string{"CHECK_BASE=" + rn.base}, nil, out)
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

// changedApps is the apps whose inputs the commits from base to the checkout dir's HEAD touch, which a check builds
// and plays; with no base, every app. An app of a workspace alone, with no build, no publish and no Containerfile in
// its folder, has nothing to build: a check never plays it.
func changedApps(dir, base string, decl declaration.Declaration) ([]string, error) {
	var names []string
	for _, a := range decl.Apps {
		if a.Build == "" && a.Publish == "" {
			if _, err := os.Stat(filepath.Join(dir, a.Containerfile())); errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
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

// run runs the repo's scripts/check.sh with args in a system of kind and name, made from the checkout dir as a
// person's workspace is: its network, its services, its tools member on the repo's image, and the apps it names,
// each built. The tools
// member's volumes are kept between runs: they hold its setup, which runs once per key (internal/system/warm.go). Up
// and the check together stop at limit, or when ctx ends. Each step goes on rec. Its error says whose fault it is
// (internal/fault): the change's own (its declaration, its build, its setup, its app, its check, its limit), or else
// crate's machine's.
func (r *Repo) run(ctx context.Context, rec *record.Run, kind, name, dir string, decl declaration.Declaration, apps []string, limit time.Duration, env, args []string, out io.Writer) error {
	// one budget of waiting for a busy store for the whole run: its image, its up and its down together (the queue's check
	// has taken it already, so the builds after the run share it; a postsubmit takes its own here)
	ctx = busyBudget(ctx)
	refuse := func(err error) error {
		fmt.Fprintf(out, "crate: %v\n", err)
		return err
	}
	image, err := imageOf(decl)
	if err != nil || image != "" {
		// A ref is the image as it is; the repo's own dev image is the system's step, in its slice (System.Image).
		rec.Step(record.Image).End(err)
	}
	if err != nil {
		return refuse(fault.Change(err))
	}
	folders, err := decl.Tools.Folders()
	if err != nil {
		return refuse(fault.Change(err))
	}
	if len(folders) == 0 {
		folders = []string{"node_modules"}
	}
	var keep []string
	for _, folder := range folders {
		keep = append(keep, member.VolumeName(name, folder))
	}
	var annotations map[string]string
	if len(apps) > 0 {
		source := ""
		if url, err := r.git("remote", "get-url", "github"); err == nil {
			source = ship.Source(url)
		}
		// the same commit the keep names, and the same time the run files carry
		commit, err := work(dir, "rev-parse", "HEAD")
		if err != nil {
			return refuse(err)
		}
		stamp, err := work(dir, "log", "-1", "--format=%cI", commit)
		if err != nil {
			return refuse(err)
		}
		created, err := time.Parse(time.RFC3339, stamp)
		if err != nil {
			return refuse(err)
		}
		annotations = ship.Annotations(source, commit, created)
	}
	s := system.New(machine.Default(), system.Spec{
		Kind:        kind,
		Name:        name,
		Checkout:    dir,
		Image:       image,
		Mounts:      []system.Mount{{Path: r.Bare}},
		Env:         env,
		Keep:        keep,
		Out:         out,
		Record:      rec,
		Annotations: annotations,
		Apps:        apps,
	})
	if err := s.Hold(); err != nil {
		return refuse(err)
	}
	if err := s.Image(ctx); err != nil {
		s.Remove(keep)
		return refuse(err)
	}
	// The dev image this check runs in goes to the registry by its hash, in the background (cache.go).
	if decl.Image == "dev" {
		if err := r.StartCache(); err != nil {
			fmt.Fprintf(out, "crate: the dev image's push did not start: %v\n", err)
		}
	}
	defer func() {
		if err := s.Remove(keep); err != nil {
			fmt.Fprintf(out, "crate: %v\n", err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// The limit is the change's own (crate.toml's timeout), less the time its asks wait for a store that does not answer;
	// a stop is the caller's, and no one's fault.
	began, spent0 := time.Now(), process.BudgetOf(ctx).Spent()
	stopped := func() error {
		return stoppedBy(ctx, kind, limit, time.Since(began)-(process.BudgetOf(ctx).Spent()-spent0), refuse)
	}
	if err := s.Up(ctx); err != nil {
		if ctx.Err() != nil {
			return stopped()
		}
		return refuse(err)
	}
	if err := s.Fetch(ctx, out); err != nil {
		if ctx.Err() != nil {
			return stopped()
		}
		return refuse(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "scripts", "check.sh")); err != nil || info.Mode().Perm()&0o111 == 0 {
		return refuse(fault.Change(errors.New("scripts/check.sh is missing, or not executable")))
	}
	step := rec.Step(record.Check)
	// what the check printed, as its failure's reason: the end of it, and each crate-step: line's own lines
	said := &lastLines{}
	steps := &stepWriter{out: out, rec: rec, tail: said}
	code, err := s.Run(ctx, append([]string{"scripts/check.sh"}, args...), nil, nil, steps, io.MultiWriter(out, said))
	steps.flush()
	said.flush()
	switch {
	case ctx.Err() != nil:
		// past its limit is the change's own, and any other stop is crate's: the step says which, as the run does
		err := stopped()
		reason := "stopped"
		if fault.IsChange(err) {
			reason = firstLine(err)
		}
		step.EndWith(err, reason)
		return err
	case err != nil:
		step.End(err)
		return refuse(err)
	case code >= 125 && code <= 127:
		// podman exec keeps 125 to 127 for its own failures: check.sh is there and executable (above)
		err := fmt.Errorf("podman exec exited %d: podman could not run scripts/check.sh", code)
		step.End(err)
		return refuse(err)
	case code != 0:
		reason := said.whole()
		if reason == "" {
			reason = fmt.Sprintf("scripts/check.sh exited %d and printed nothing", code)
		}
		err := fault.Change(fmt.Errorf("scripts/check.sh exited %d", code))
		step.EndWith(err, reason)
		return err
	}
	step.End(nil)
	// A passed check keeps the image of each app it built that ships, by the hash of the app's inputs, until a green main
	// holds them and it is published (ship.go).
	if kind == system.Check {
		for _, a := range decl.Apps {
			if a.Publish == "" || !slices.Contains(apps, a.Name) {
				continue
			}
			hash, err := devimage.InputsHash(dir, "HEAD", a.Inputs())
			if err == nil {
				err = s.KeepApp(ctx, a.Name, r.keptApp(a.Name, hash))
			}
			if err != nil {
				return refuse(fmt.Errorf("the check passed, but the image of %s is not kept to ship: %w", a.Name, err))
			}
		}
		// A passed check packs each npm version its land would make, in the tools member that checked it (npm.go).
		if decl.Ship == ShipNpm {
			if err := r.packNpm(ctx, s, dir, decl, rec, out); err != nil {
				if ctx.Err() != nil {
					return stopped()
				}
				return err
			}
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

// readDeclaration reads crate.toml at the checkout dir; a checkout with none has an empty one.
func readDeclaration(dir string) (declaration.Declaration, error) {
	data, err := os.ReadFile(filepath.Join(dir, "crate.toml"))
	if errors.Is(err, os.ErrNotExist) {
		return declaration.Declaration{}, nil
	}
	if err != nil {
		return declaration.Declaration{}, err
	}
	return declaration.Parse(data)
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
