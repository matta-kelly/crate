package system

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/record"
)

// A workspace is level when it is what its folder asks for now. To make it so is five steps, each a func of this file:
//
//	look     reads what the folder asks for, part by part (plan), and what podman has
//	refuse   ends it when what podman has is not this folder's to change
//	clear    takes away what a killed or failed podman left half made, and then it looks again
//	compare  says which parts are not as the folder asks for (differs)
//	act      makes, starts or replaces each of those, in order, and the apps side by side
//
// It is all done beside the commands that run in the workspace when nothing is to be made or taken away: when all is level,
// or a pod is only to be started again (compare), as an app is for an edit of its code. Else it is alone in the workspace.

// The notes of a change that say what its up asked for: its kind, when names were last passed (up -e) and which, never a
// value, and when its services were last asked for again. The last two name the podman secrets and the built images it may
// have, which have no label.
const kindNote, passedNote, againNote, secretsNote, imagesNote = "kind", "passed", "again", "secrets", "images"

// wholeNote says that nothing of the workspace is half made: it is away while podman makes, starts or removes a thing.
const wholeNote = "whole"

// setupName is the step of [tools] setup, and its note: the key of what the setup that passed was made from.
const setupName = "setup"

// unwell begins the note of an app that did not pass its health command: up asks again, and a command does not wait for it.
const unwell = "unwell "

// asked is what an up asks for beside what the folder holds: when names were passed (up -e) with each, and when the services
// were asked for again. "" is what the last up asked for, by its note.
type asked struct{ passed, again string }

// view is what one look finds.
type view struct {
	plan
	asked   asked
	things  []Thing          // what podman has
	have    map[string]Thing // the same, by kind and name
	theirs  []Thing          // what has this workspace's names, and is not this folder's
	gone    []Thing          // what is this folder's, and it does not ask for now; never its data
	whole   bool             // nothing is half made
	skipped bool             // setup has not passed, and is left out with all that waits for it (NoSetup)
}

// Level makes the workspace what its folder asks for now, changes nothing that is so already, and never removes a volume.
// It gives the change held as a command's, so what the caller runs meets just that, and the caller releases it.
func (s *System) Level(ctx context.Context) (*change.Held, error) {
	now := asked{}
	if len(s.spec.Pass) > 0 {
		now.passed = stamp() + " " + strings.Join(s.spec.Pass, " ")
	}
	return s.level(ctx, now)
}

// Services makes the services again, with their data, and the rest as Level does.
func (s *System) Services(ctx context.Context) (*change.Held, error) {
	return s.level(ctx, asked{again: stamp()})
}

func stamp() string { return fmt.Sprint(time.Now().UnixNano()) }

func (s *System) level(ctx context.Context, now asked) (held *change.Held, err error) {
	ctx = s.keepBudget(ctx)
	if s.kind != s.spec.Kind {
		fmt.Fprintf(s.out(), "crate: %s is an attempt, with no way out and no route, until crate down\n", s.spec.Name)
	}
	step := s.spec.Record.Step(record.Hold)
	if s.kind == Attempt { // the machine counts these
		var release func()
		if release, err = s.turn(ctx); err == nil {
			defer release()
		}
	}
	alone := now != asked{}
	if err == nil {
		held, err = s.lock(ctx, alone)
	}
	step.End(err)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil && held != nil {
			held.Release()
			held = nil
		}
	}()
	if err := s.Image(ctx); err != nil {
		return held, err
	}
	up, cancel := context.WithTimeout(ctx, limit.Up())
	defer cancel()
	level, skipped := false, false
	if !alone {
		if level, skipped, err = s.isLevel(up, nil, nil); err == nil && !level {
			err = held.Turn(func() (err error) { level, skipped, err = s.isLevel(up, nil, held); return err })
		}
		if err == nil && !level {
			held.Release()
			held, err = s.lock(ctx, true)
		}
	}
	if err == nil && !level {
		skipped, err = s.makeLevel(up, held, now)
	}
	if err != nil {
		return held, err
	}
	if s.edited != "" {
		var names []string
		for line := range strings.Lines(s.edited) {
			names = append(names, strings.TrimSpace(line[2:]))
		}
		fmt.Fprintf(s.out(), "crate: what you changed in %s is not in the dev image, as crate makes that of the commit: commit it, and the next up or run has it\n", strings.Join(names, ", "))
	}
	if skipped {
		fmt.Fprintln(s.out(), "crate: setup has not passed for what this folder holds now, so the command runs in an environment that does not match it")
	}
	return held, held.Share()
}

// Same says whether the workspace is what its folder asks for now, by the things podman keeps, and changes nothing.
func (s *System) Same(ctx context.Context, things []Thing) (same bool, err error) {
	image, hash, err := devimage.Of(devimage.Options{Root: s.spec.Checkout})
	if err != nil {
		return false, err
	}
	s.image = image + ":" + hash // as Image puts it on the machine
	same, _, err = s.isLevel(ctx, things, nil)
	return same, err
}

// isLevel says whether all is as the folder asks for. It changes nothing, but in the turn of one who holds the name it makes
// it so when that needs no more than starts. It asks podman for what has the name alone, when the caller has no things:
// nothing else can have the names of its things.
func (s *System) isLevel(ctx context.Context, things []Thing, turn *change.Held) (level, skipped bool, err error) {
	given := things != nil
	if !given {
		if things, err = inventory(ctx, "--filter", "label="+nameLabel+"="+s.spec.Name); err != nil {
			return false, false, err
		}
	}
	v, err := s.look(ctx, things, asked{})
	if err == nil {
		err = s.refuse(v)
	}
	if err != nil || !v.whole {
		return false, false, err
	}
	level, starts := s.compare(v)
	if !level && starts && turn != nil {
		_, err := s.act(ctx, turn, v)
		return err == nil, v.skipped, err
	}
	if level {
		steps := s.steps()
		for _, p := range v.parts {
			steps.at(p, false)
			// a service that ends again and again is listed as running at one look, and not at the next
			if !given && p.app == "" && p.waits() && v.have[podKind+" "+strings.TrimPrefix(p.name, "ready ")].Restarted {
				err = errors.Join(err, p.make(ctx))
			}
		}
		steps.end(nil)
	}
	return level, v.skipped, err
}

// makeLevel makes all as the folder asks for. It looks again after each clear, and when setup is to run in another way.
func (s *System) makeLevel(ctx context.Context, held *change.Held, now asked) (skipped bool, err error) {
	for again := true; again; {
		things, err := inventory(ctx)
		if err != nil {
			return false, err
		}
		v, err := s.look(ctx, things, now)
		if err == nil {
			err = s.refuse(v)
		}
		if err == nil {
			err = s.keepPassed(ctx, held, v, now)
		}
		if err == nil {
			err = s.begin(held, v)
		}
		if err != nil {
			return false, err
		}
		if again, err = s.clear(ctx, held, v); err == nil && !again {
			skipped = v.skipped
			again, err = s.act(ctx, held, v)
		}
		if err != nil {
			return false, err
		}
	}
	return skipped, nil
}

// look reads what the folder asks for now, and what is there of it among the things.
func (s *System) look(ctx context.Context, things []Thing, now asked) (v view, err error) {
	folder := s.spec.Checkout
	v = view{things: things, have: map[string]Thing{}, whole: change.Note(folder, wholeNote) != "",
		asked: asked{cmp.Or(now.passed, change.Note(folder, passedNote)), cmp.Or(now.again, change.Note(folder, againNote))}}
	if v.plan, err = s.plan(ctx, v.asked); err != nil {
		return v, err
	}
	for _, t := range things {
		v.have[t.Kind+" "+t.Name] = t
	}
	v.theirs = others(things, folder, s.spec.Name) // by name, whether the folder asks for it or not
	for _, p := range v.parts {
		if t, there := v.of(p); there && t.Folder() != folder && !slices.ContainsFunc(v.theirs, func(o Thing) bool { return o.Ref == t.Ref }) {
			v.theirs = append(v.theirs, t)
		}
	}
	v.gone = slices.DeleteFunc(Of(things, folder), func(t Thing) bool {
		return t.Kind == volumeKind || slices.ContainsFunc(v.parts, func(p part) bool { return p.kind == t.Kind && p.name == t.Name })
	})
	at := slices.IndexFunc(v.parts, func(p part) bool { return p.name == setupName })
	if s.spec.NoSetup && at >= 0 && change.Note(folder, setupName) != v.parts[at].key {
		// its apps wait for setup too, and stay as they are, with all that an edit since would take away
		v.skipped, v.parts, v.gone, v.secrets = true, v.parts[:at], nil, strings.Fields(change.Note(folder, secretsNote))
	}
	return v, nil
}

// of is what podman has for a part.
func (v view) of(p part) (Thing, bool) {
	t, there := v.have[p.kind+" "+p.name]
	return t, there
}

// refuse is an error when the names are another's, or when an attempt is asked for where a person's workspace is up.
func (s *System) refuse(v view) error {
	if len(v.theirs) > 0 {
		return conflict(s.spec.Name, v.theirs)
	}
	if s.kind == Attempt && change.Note(s.spec.Checkout, kindNote) != Attempt && len(Of(v.things, s.spec.Checkout)) > 0 {
		return fmt.Errorf("this checkout's workspace %s is up: an attempt runs in a worktree of its own, so run crate down first", s.spec.Name)
	}
	return nil
}

// begin places the workspace on the machine, and notes what it was asked for and what it may have that has no label, before
// anything of it is made.
func (s *System) begin(held *change.Held, v view) error {
	images := ""
	for _, a := range s.spec.Apps {
		images += s.appPod(a) + " "
	}
	_, err := s.place()
	return errors.Join(err, held.SetNote(change.NameNote, s.spec.Name), held.SetNote(passedNote, v.asked.passed), held.SetNote(againNote, v.asked.again),
		held.SetNote(secretsNote, strings.TrimSpace(change.Note(held.Folder, secretsNote)+" "+strings.Join(v.secrets, " "))),
		held.SetNote(kindNote, s.kind), held.SetNote(imagesNote, images))
}

// passedSecret is podman's, of the workspace until its down: the values that up -e gave last, by their names. An app that is
// made again takes them from there.
func passedSecret(workspace string) string { return workspace + ".passed" }

// keepPassed keeps the values that this up was given, or reads those of an up before it. When it cannot, no app can be made,
// and it says so while all still runs.
func (s *System) keepPassed(ctx context.Context, held *change.Held, v view, now asked) error {
	names := v.asked.names()
	if s.passed != nil || len(names) == 0 || !slices.ContainsFunc(v.parts, func(p part) bool { return p.app != "" }) {
		return nil
	}
	if now.passed == "" {
		text, err := lookup(ctx, "secret", "inspect", "--showsecret", "--format", "{{.SecretData}}", passedSecret(s.spec.Name))
		if err == nil {
			err = json.Unmarshal([]byte(text), &s.passed)
		}
		for _, name := range names {
			if _, there := s.passed[name]; !there && err == nil {
				err = errors.New("no " + name + " in " + passedSecret(s.spec.Name))
			}
		}
		if err != nil {
			return fmt.Errorf("an app is to be made again, and the value that up -e gave of %s is not there, so nothing was changed: run crate up with each -e again (%w)", strings.Join(names, ", "), err)
		}
		return nil
	}
	s.passed = map[string]string{}
	for _, name := range names {
		s.passed[name] = os.Getenv(name)
	}
	text, _ := json.Marshal(s.passed)
	err := held.SetNote(passedNote, v.asked.passed) // so that the down knows of it
	if err == nil {
		_, err = s.run(ctx, bytes.NewReader(text), "podman", nil, "secret", "create", "--replace", passedSecret(s.spec.Name), "-")
	}
	return err
}

// clear drops all that runs of a workspace that a killed or failed podman left half made. A check is always cleared, of all
// but its bases (clearCheck). It says whether it did, and so whether to look again.
func (s *System) clear(ctx context.Context, held *change.Held, v view) (cleared bool, err error) {
	switch {
	case v.whole:
		return false, nil
	case isCheck(s.kind):
		return s.clearCheck(ctx, held, v)
	}
	return true, held.While(wholeNote, "whole", func() error { return dropAll(ctx, held, v.things, s.spec.Router, s.out()) })
}

// compare says whether all is as the folder asks for, and if not, whether it takes no more than to start pods that are there.
func (s *System) compare(v view) (level, starts bool) {
	if len(v.gone) > 0 || change.Note(s.spec.Checkout, secretsNote) != strings.Join(v.secrets, " ") {
		return false, false
	}
	level, starts = true, true
	for _, p := range v.parts {
		if s.differs(v, p) {
			t, _ := v.of(p)
			level, starts = false, starts && (p.waits() || p.kind == podKind && t.Labels[keyLabel] == p.key)
		}
	}
	return level, starts
}

// differs says whether a part is not there, was made from something else, or does not run. A step is there when its note holds
// its key, and the note is read now, since what is made before it may undo it.
func (s *System) differs(v view, p part) bool {
	if p.kind == stepKind {
		note := change.Note(s.spec.Checkout, p.name)
		return note != p.key && !(s.spec.Command && note == unwell+p.key)
	}
	t, there := v.of(p)
	switch {
	case !there || t.Labels[keyLabel] != p.key || p.code != change.Note(s.spec.Checkout, codeNote(p)):
		return true
	case p.app != "" && p.kind == podKind && s.spec.Command: // an app that stopped by itself holds no command back
		return !t.Running
	}
	return !t.Whole
}

// act makes each part that differs what the folder asks for: what all share, then the apps side by side, as none waits for
// another, then what comes after them. It says whether to look again: a check's setup that cannot fill its bases runs in
// another way.
func (s *System) act(ctx context.Context, held *change.Held, v view) (again bool, err error) {
	shared, apps, last := v.byApp()
	if again, err = s.makeParts(ctx, held, v, shared); err != nil || again {
		return again, err
	}
	failed := make([]error, len(apps)) // one that fails stops no other: a podman that is stopped leaves half a pod
	var all sync.WaitGroup
	for i, app := range apps {
		all.Go(func() { _, failed[i] = s.makeParts(ctx, held, v, app) })
	}
	all.Wait()
	if err = errors.Join(failed...); err == nil {
		_, err = s.makeParts(ctx, held, v, last)
	}
	if err != nil {
		return false, err
	}
	for _, t := range v.gone {
		if err := held.While(wholeNote, "whole", func() error { return drop(ctx, t, s.out()) }); err != nil {
			return false, err
		}
	}
	return false, errors.Join(dropNoted(ctx, held, secretsNote, v.secrets, s.out()), held.SetNote(secretsNote, strings.Join(v.secrets, " ")))
}

// byApp is the parts of each app by itself, those before them, and those after.
func (v view) byApp() (shared []part, apps [][]part, last []part) {
	for _, p := range v.parts {
		switch {
		case p.app == "" && apps == nil:
			shared = append(shared, p)
		case p.app == "":
			last = append(last, p)
		case apps == nil || apps[len(apps)-1][0].app != p.app:
			apps = append(apps, []part{p})
		default:
			apps[len(apps)-1] = append(apps[len(apps)-1], p)
		}
	}
	return shared, apps, last
}

// makeParts makes each of the parts that differs, one after the other, and records its steps.
func (s *System) makeParts(ctx context.Context, held *change.Held, v view, parts []part) (again bool, err error) {
	steps := s.steps()
	defer func() { steps.end(err) }()
	for _, p := range parts {
		todo := s.differs(v, p)
		if steps.at(p, todo); !todo {
			continue
		}
		if p.kind == stepKind {
			err = s.takeStep(ctx, held, p)
		} else {
			err = s.makeThing(ctx, held, v, p)
		}
		if errors.Is(err, errRefused) {
			return true, held.SetNote(basesNote, each+p.key)
		}
		if err != nil {
			return false, err
		}
	}
	return false, nil
}

// steps are those of a run's record, one after the other: each has the parts that follow one another in it. A person is told
// of each as it begins.
type steps struct {
	run   *record.Run
	out   io.Writer
	check bool
	name  string // of the one that is recorded now
	now   *record.Step
}

func (s *System) steps() *steps {
	return &steps{run: s.spec.Record, out: s.out(), check: isCheck(s.kind)}
}

// at is where the record is now: at a part, which is to do or is level. A workspace's setup is a step only when it runs. Of a
// check only what is done is a step, but its setup always is.
func (r *steps) at(p part, todo bool) {
	if of := p.step + p.app; of != r.name && (todo || (p.step == record.Setup) == r.check) {
		r.end(nil)
		if r.name = of; p.step != "" {
			r.now = r.run.Step(p.step).For(p.app)
			if !r.check && todo {
				fmt.Fprintf(r.out, "crate: %s starts\n", strings.TrimSpace(p.step+" "+p.app))
			}
		}
	}
}

func (r *steps) end(err error) {
	r.now.End(err)
	r.now = nil
}

// takeStep does a step, and its note says so once it has passed.
func (s *System) takeStep(ctx context.Context, held *change.Held, p part) error {
	err := held.While(p.name, p.key, func() error { return p.make(ctx) })
	switch {
	case err == nil || ctx.Err() != nil || isCheck(s.kind):
		return err
	case s.spec.Command && p.app != "":
		fmt.Fprintf(s.out(), "crate: the command runs, though not all of its workspace does: %v\n", err)
		return held.SetNote(p.name, unwell+p.key)
	case p.name == setupName:
		return fmt.Errorf("%w\nto mend it from inside the workspace: crate run --no-setup <command>", err)
	}
	return err
}

// codeNote is the note of the code that an app started with last.
func codeNote(p part) string { return "code " + p.name }

// makeThing makes a thing, or starts it when it is there as it should be, and only does not run or began with other code. The
// step that it undoes is to do again.
func (s *System) makeThing(ctx context.Context, held *change.Held, v view, p part) error {
	t, there := v.of(p)
	same := there && t.Labels[keyLabel] == p.key
	if p.undoes != "" {
		if err := held.SetNote(p.undoes, ""); err != nil {
			return err
		}
	}
	if p.code != "" { // as it was read before the start
		if err := held.SetNote(codeNote(p), p.code); err != nil {
			return err
		}
	}
	return held.While(wholeNote, "whole", func() error {
		switch {
		case same && p.kind == podKind:
			return s.startPod(ctx, t.Ref, p.app != "")
		case same:
			_, err := s.call(ctx, "start", t.Ref)
			return err
		case there && (p.kind == containerKind || p.app != ""): // --replace leaves the volumes of a container's image, and waits for an app
			return errors.Join(drop(ctx, t, s.out()), p.make(ctx))
		}
		return p.make(ctx)
	})
}

// lock holds the workspace's name for the change, and says for whom when it has to wait. Its folder is seen by that.
func (s *System) lock(ctx context.Context, alone bool) (*change.Held, error) {
	soon, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	held, err := change.Hold(soon, s.spec.Checkout, s.spec.Name, alone)
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(s.out(), "crate: %s waits for %s\n", s.spec.Name, cmp.Or(strings.Join(change.Users(s.spec.Name), ", "), "a crate command that is in it"))
		long, cancel := context.WithTimeout(ctx, limit.Up())
		defer cancel()
		held, err = change.Hold(long, s.spec.Checkout, s.spec.Name, alone)
	}
	if err != nil {
		return nil, err
	}
	return held, change.Seen(s.spec.Checkout)
}
