package system

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/record"
)

// The notes of a change that say what its up asked for: its kind, when names were last passed (up -e) and which, never a
// value, and when its services were last asked for again. The last two name the podman secrets and the built images it may
// have, which have no label.
const kindNote, passedNote, againNote, secretsNote, imagesNote = "kind", "passed", "again", "secrets", "images"

// Level makes the workspace what its folder asks for now, changes nothing that is so already, and never removes a volume.
// It gives the change held as a command's, so what the caller runs meets just that, and the caller releases it.
func (s *System) Level(ctx context.Context) (held *change.Held, err error) {
	ctx = s.keepBudget(ctx)
	s.resolveEngine(ctx)
	if s.attempt() && s.spec.Kind != Attempt {
		fmt.Fprintf(s.out(), "crate: %s is an attempt, with no way out and no route, until crate down\n", s.spec.Name)
		s.spec.Kind = Attempt
	}
	if len(s.spec.Pass) > 0 {
		s.passed = stamp() + " " + strings.Join(s.spec.Pass, " ")
	}
	step := s.spec.Record.Step(record.Hold)
	if s.spec.Kind == Attempt { // the machine counts these
		if err = s.turn(ctx); err == nil {
			defer s.release()
		}
	}
	alone := s.passed+s.again != ""
	if err == nil {
		held, err = s.lock(ctx, alone)
	}
	step.End(err)
	if err != nil {
		return nil, err
	}
	if err := s.Image(ctx); err != nil {
		held.Release()
		return nil, err
	}
	up, cancel := context.WithTimeout(ctx, limit.Up())
	defer cancel()
	for {
		same, err := s.level(up, held, alone)
		if same {
			if s.skipped {
				fmt.Fprintln(s.out(), "crate: setup has not passed for what this folder holds now, so the command runs in an environment that does not match it")
			}
			return held, held.Share()
		}
		held.Release()
		if err != nil {
			return nil, err
		}
		alone = true
		if held, err = s.lock(ctx, alone); err != nil {
			return nil, err
		}
	}
}

// attempt says whether the workspace was made as one: it is one until its down, whoever asks.
func (s *System) attempt() bool { return change.Note(s.spec.Checkout, kindNote) == Attempt }

// Same says whether the workspace is what its folder asks for now, by the things podman keeps, and changes nothing.
func (s *System) Same(ctx context.Context, things []Thing) (same bool, err error) {
	if s.attempt() {
		s.spec.Kind = Attempt
	}
	s.known = things
	if s.image, err = devimage.Tag(devimage.Options{Root: s.spec.Checkout}); err != nil {
		return false, err
	}
	return s.level(ctx, nil, false)
}

// Services makes the services again, with their data, and the rest as Level does.
func (s *System) Services(ctx context.Context) (*change.Held, error) {
	s.again = stamp()
	return s.Level(ctx)
}

func stamp() string { return fmt.Sprint(time.Now().UnixNano()) }

// Down ends the change for its owner: all it runs and its data, never its folder, and nothing that is not its own. With
// left, it is asked for from outside, and ends only a change that no folder is there for.
func (s *System) Down(ctx context.Context, left bool) error {
	held, err := s.lock(ctx, true)
	if err != nil {
		return err
	}
	defer held.Release()
	proof := change.Asked(s.spec.Checkout)
	if left {
		if proof, err = change.Left(s.spec.Checkout); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limit.Up())
	defer cancel()
	if err := Remove(ctx, held, proof, s.spec.Router, s.out()); err != nil {
		return err
	}
	things, err := Inventory(ctx)
	if theirs := others(things, s.spec.Checkout, s.spec.Name); err == nil && !left && len(theirs) > 0 {
		return conflict(s.spec.Name, theirs)
	}
	return err
}

// Land ends the change whose folder landed, sent as the one commit and on main as the other: its folder and its branch, then
// all it runs and its data. Else it is kept, and the error says why. What is read before the lock only saves a wait for it.
func (s *System) Land(ctx context.Context, sent, as string) error {
	if _, err := change.Landed(s.spec.Checkout, sent, as); err != nil {
		return err
	}
	held, err := s.lock(ctx, true)
	if err != nil {
		return err
	}
	defer held.Release()
	ctx, cancel := context.WithTimeout(ctx, limit.Up())
	defer cancel()
	things, err := Inventory(ctx)
	if err == nil {
		err = Stop(ctx, held, things) // so that nothing of it writes in the folder from here
	}
	if err != nil {
		return err
	}
	proof, err := change.Landed(s.spec.Checkout, sent, as)
	if err == nil {
		err = held.RemoveFolder(proof)
	}
	if err != nil {
		return err
	}
	if err := Remove(ctx, held, proof, s.spec.Router, s.out()); err != nil {
		fmt.Fprintf(s.out(), "crate: the folder is gone, and not all that ran for it: crate down %s ends the rest\n%v\n", s.spec.Checkout, err)
	}
	return nil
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

// level compares each part with what is there, and says whether they are the same. With act it makes them the same,
// but after a podman that was killed or failed it only clears what that left, and the next look makes it all again.
func (s *System) level(ctx context.Context, held *change.Held, act bool) (same bool, err error) {
	things := s.known
	if things == nil {
		var filters []string
		if !act { // to see that all is as it should be, what has the name is enough: nothing else can have the names of its things
			filters = []string{"--filter", "label=" + nameLabel + "=" + s.spec.Name}
		}
		if things, err = inventory(ctx, filters...); err != nil {
			return false, err
		}
	}
	have := map[string]Thing{}
	for _, t := range things {
		have[t.Kind+" "+t.Name] = t
	}
	passed := cmp.Or(s.passed, change.Note(s.spec.Checkout, passedNote))
	parts, secrets, err := s.parts(ctx, passed)
	if err != nil {
		return false, err
	}
	theirs := others(things, s.spec.Checkout, s.spec.Name) // by name, whether the folder asks for it or not
	for _, p := range parts {
		if t, there := have[p.kind+" "+p.name]; there && t.Folder() != s.spec.Checkout && !slices.ContainsFunc(theirs, func(o Thing) bool { return o.Ref == t.Ref }) {
			theirs = append(theirs, t)
		}
	}
	if len(theirs) > 0 {
		return false, conflict(s.spec.Name, theirs)
	}
	if s.spec.Kind == Attempt && !s.attempt() && len(Of(things, s.spec.Checkout)) > 0 {
		return false, fmt.Errorf("this checkout's workspace %s is up: an attempt runs in a worktree of its own, so run crate down first", s.spec.Name)
	}
	wanted, images := strings.Join(secrets, " "), ""
	for _, a := range s.spec.Apps {
		images += s.appPod(a) + " "
	}
	whole := change.Note(s.spec.Checkout, networkKind) != ""
	if !whole && !act {
		return false, nil
	}
	if act {
		_, err = s.place()
		err = errors.Join(err, held.SetNote(change.NameNote, s.spec.Name), held.SetNote(passedNote, passed),
			held.SetNote(againNote, cmp.Or(s.again, change.Note(s.spec.Checkout, againNote))),
			held.SetNote(secretsNote, strings.TrimSpace(change.Note(s.spec.Checkout, secretsNote)+" "+wanted)),
			held.SetNote(kindNote, s.spec.Kind), held.SetNote(imagesNote, images))
		if err != nil {
			return false, err
		}
	}
	if !whole && gate(s.spec.Kind) {
		other := func(t Thing) bool { return !slices.Contains(strings.Fields(s.kept), t.Name) }
		// only the bases that this check wants are there, once the one before it took all else with it
		whole = s.clean && !slices.ContainsFunc(Of(things, s.spec.Checkout), other)
		if err := held.SetNote(setupName, s.kept); err != nil {
			return false, err
		}
		if !whole {
			return false, held.While(networkKind, "whole", func() error { return Remove(ctx, held, change.Asked(held.Folder), nil, s.out()) })
		}
		if err := held.SetNote(networkKind, "whole"); err != nil {
			return false, err
		}
	}
	if !whole {
		return false, held.While(networkKind, "whole", func() error { return dropAll(ctx, held, things, s.spec.Router, s.out()) })
	}
	for _, t := range Of(things, s.spec.Checkout) { // what the folder does not ask for now goes, but never its data
		if t.Kind != volumeKind && !slices.ContainsFunc(parts, func(p part) bool { return p.kind == t.Kind && p.name == t.Name }) {
			parts = append(parts, part{kind: t.Kind, name: t.Name, key: "gone", undoes: "gone", make: func() error { return drop(ctx, t, s.out()) }})
		}
	}
	if at := slices.IndexFunc(parts, func(p part) bool { return p.name == setupName }); s.spec.NoSetup && at >= 0 && change.Note(s.spec.Checkout, setupName) != parts[at].key {
		s.skipped, parts, wanted = true, parts[:at], change.Note(s.spec.Checkout, secretsNote) // its apps wait for setup too, and stay as they are
		secrets = strings.Fields(wanted)
	}
	differs := func(p part) bool {
		t, there := have[p.kind+" "+p.name]
		switch note := change.Note(s.spec.Checkout, p.name); {
		case p.kind == stepKind:
			return note != p.key && !(s.spec.Command && note == unwell+p.key)
		case !there || t.Labels[keyLabel] != p.key:
			return true
		case p.app != "" && p.kind == podKind && s.spec.Command: // an app that stopped by itself holds no command back
			return !t.Running
		}
		return !t.Whole
	}
	if !act && (slices.ContainsFunc(parts, differs) || change.Note(s.spec.Checkout, secretsNote) != wanted) {
		return false, nil
	}
	var step *record.Step
	defer func() { step.End(err) }()
	at := "" // the step that is recorded now
	for _, p := range parts {
		todo := differs(p)
		// a workspace's setup is a step only when it runs. Of a check only what is done is a step, but its setup always is
		if of := p.step + p.app; of != at && (todo || (p.step == record.Setup) == gate(s.spec.Kind)) {
			step.End(nil)
			if step, at = nil, of; p.step != "" {
				step = s.spec.Record.Step(p.step).For(p.app)
			}
		}
		if !todo {
			continue
		}
		t, there := have[p.kind+" "+p.name]
		same := there && t.Labels[keyLabel] == p.key
		do := p.make
		switch {
		case same && p.kind == podKind:
			do = func() error { return s.startPod(ctx, t.Ref, s.placed) }
		case same:
			do = func() error { _, err := s.call(ctx, "start", t.Ref); return err }
		case there && (p.kind == containerKind || p.app != ""): // --replace leaves the volumes of a container's image, and waits for an app
			do = func() error { return errors.Join(drop(ctx, t, s.out()), p.make()) }
		}
		note, text := p.name, p.key
		if p.kind != stepKind {
			note, text = networkKind, "whole"
			if p.undoes != "" {
				err = held.SetNote(p.undoes, "")
			}
			if err != nil {
				return false, err
			}
		}
		err := held.While(note, text, do)
		if errors.Is(err, errRefused) {
			return false, held.SetNote(setupName, each+p.key)
		}
		if err != nil && ctx.Err() == nil && s.spec.Command && p.kind == stepKind && p.app != "" {
			fmt.Fprintf(s.out(), "crate: the command runs, though not all of its workspace does: %v\n", err)
			err = held.SetNote(note, unwell+text)
		}
		if err != nil && ctx.Err() == nil && p.name == setupName && !gate(s.spec.Kind) {
			err = fmt.Errorf("%w\nto mend it from inside the workspace: crate run --no-setup <command>", err)
		}
		if err != nil {
			return false, err
		}
	}
	if act {
		err = errors.Join(dropNoted(ctx, held, secretsNote, secrets, s.out()), held.SetNote(secretsNote, wanted))
	}
	return err == nil, err
}

// setupName is the step of [tools] setup, and its note.
const setupName = "setup"

// unwell begins the note of an app that did not pass its health command: up asks again, and a command does not wait for it.
const unwell = "unwell "
