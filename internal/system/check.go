package system

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/record"
)

// A check and postsubmit, which this package calls a check alike, are workspaces too, of the queue's own checkouts, made by
// the same steps (level.go) and ended by the same removal. What differs is here: one is alone in its name from Hold to End,
// it starts clean, its apps are built, and it keeps only its bases.
//
// A base is a tools volume that [tools] setup filled once, from a read-only checkout. Each run mounts it as an overlay, so it
// reads what setup made, and what it writes goes with it. The bases are kept for as long as their note holds the key of
// what setup is made from, and names them. A setup that writes outside its volumes cannot fill a base (the read-only checkout
// refuses it), nor can one that needs a service (none runs yet): its note begins with each, and it runs in each run, in the
// tools member, over the volumes of the run before. The volumes of a repo with no setup are kept that way too.

// errRefused is a setup that did not fill its bases.
var errRefused = errors.New("setup needs more than its volumes")

// basesNote is the note of a check's bases, and the step that fills them. each begins the note of volumes that the tools
// member writes to themselves.
const basesNote, each = "bases", "each "

// isCheck says that a kind is a check or postsubmit.
func isCheck(kind string) bool { return kind == Check || kind == Postsubmit }

// OfQueue says that a folder is a check's or postsubmit's: it runs now, or was killed, or only its bases are kept.
func OfQueue(folder string) bool {
	kind := change.Note(folder, kindNote)
	return isCheck(kind) || kind == "" && change.Note(folder, basesNote) != ""
}

// turn waits for the machine to have a place for one more of the kind, as many as its [count], and ends what a check that
// was killed there left.
func (s *System) turn(ctx context.Context) (release func(), err error) {
	stays := func(folder string) bool { // an attempt has its place until its down, and a check for as long as it lives
		if change.Note(folder, kindNote) != Attempt {
			return false
		}
		has, err := lookup(ctx, "network", "ls", "-q", "--filter", "label="+folderLabel+"="+folder)
		return err != nil || has != ""
	}
	soon, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	left := ""
	if release, left, err = s.m.Hold(soon, s.kind, s.spec.Name, s.spec.Checkout, stays); err != nil && soon.Err() != nil && ctx.Err() == nil {
		if s.kind == Attempt {
			fmt.Fprintf(s.out(), "crate: %s waits for its turn: the machine runs as many attempts now as its [count] lets it\n", s.spec.Name)
		}
		long, cancel := context.WithTimeout(ctx, limit.Hold())
		defer cancel()
		release, left, err = s.m.Hold(long, s.kind, s.spec.Name, s.spec.Checkout, stays)
	}
	if err != nil || !isCheck(change.Note(left, kindNote)) {
		return release, err
	}
	soon, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if dead, held := change.Hold(soon, left, change.Note(left, change.NameNote), true); held == nil { // else another is at it
		defer dead.Release()
		if err := Remove(ctx, dead, change.Asked(left), nil, s.out()); err != nil {
			fmt.Fprintf(s.out(), "crate: what a check that was killed left of %s is still there: %v\n", dead.Name, err)
		}
	}
	return release, nil
}

// Hold waits for the check's place on its machine and takes its name, both until End.
func (s *System) Hold(ctx context.Context) error {
	if err := CheckName(s.spec.Name); err != nil {
		return err
	}
	step := s.spec.Record.Step(record.Hold)
	release, err := s.turn(ctx)
	if s.release = release; err == nil {
		if s.held, err = s.lock(ctx, true); err == nil {
			s.held.Used()
			s.clean = change.Note(s.spec.Checkout, kindNote) == "" // Remove forgets it last
			// whoever finds what is left of it, knows it is a check's
			err = errors.Join(s.held.SetNote(change.NameNote, s.spec.Name), s.held.SetNote(kindNote, s.kind))
			if err != nil {
				s.held.Release()
			}
		}
		if err != nil {
			s.release()
		}
	}
	step.End(err)
	return err
}

// Up makes a check anew: nothing of a run before it is there but its bases.
func (s *System) Up(ctx context.Context) error {
	ctx = s.keepBudget(ctx)
	if err := s.held.SetNote(wholeNote, ""); err != nil { // so it begins with a removal, when there is something to remove
		return err
	}
	_, err := s.makeLevel(ctx, s.held, asked{})
	return err
}

// clearCheck takes away all that is there but the bases this check wants, unless they are all there is: then the check before
// it took all else with it.
func (s *System) clearCheck(ctx context.Context, held *change.Held, v view) (cleared bool, err error) {
	if err := held.SetNote(basesNote, v.bases.kept); err != nil {
		return false, err
	}
	other := func(t Thing) bool { return !slices.Contains(strings.Fields(v.bases.kept), t.Name) }
	if s.clean && !slices.ContainsFunc(Of(v.things, held.Folder), other) {
		return false, held.SetNote(wholeNote, "whole")
	}
	return true, held.While(wholeNote, "whole", func() error { return Remove(ctx, held, change.Asked(held.Folder), nil, s.out()) })
}

// End ends the check: all but its bases goes, by its own time and not the run's, and then its name and its place.
func (s *System) End() error {
	ctx, cancel := context.WithTimeout(s.storeCtx(context.Background()), limit.Up())
	defer cancel()
	err := Remove(ctx, s.held, change.Asked(s.spec.Checkout), nil, s.out())
	s.held.Release()
	s.release()
	for _, r := range s.masked {
		r()
	}
	s.masked = nil
	return err
}

// bases is what a check knows of its tools volumes.
type bases struct {
	want string // the note they have once setup filled them: its key, and their names
	kept string // the note of what is there now that this check can use: want, or each and want, or "" for nothing
}

// fill says that the volumes are bases, which setup fills when they are not filled yet.
func (b bases) fill() bool { return b.want != "" && !strings.HasPrefix(b.kept, each) }

// basesOf is what the folder asks for of its volumes, against what the check before this one left there.
func (s *System) basesOf(src source) bases {
	names := ""
	for _, v := range src.tools.Volumes {
		names += " " + v.Name
	}
	b := bases{want: src.setup + names, kept: change.Note(s.spec.Checkout, basesNote)}
	if src.decl.Tools.Setup == "" {
		b.kept = each + names
	} else if b.kept != b.want && b.kept != each+b.want {
		b.kept = ""
	}
	return b
}

// setupKey is the key of setup's output, as the label holds it.
func (s *System) setupKey(decl declaration.Declaration, folders []string) string {
	h := sha256.New()
	fmt.Fprintf(h, "image %s\nsetup %s\nvolumes %s\n", s.image, decl.Tools.Setup, strings.Join(folders, " "))
	keys := make([]string, 0, len(decl.Tools.Env))
	for key := range decl.Tools.Env {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		fmt.Fprintf(h, "env %s=%s\n", key, decl.Tools.Env[key])
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

// primePart is the step that fills the bases.
func (s *System) primePart(src source, b bases) part {
	return part{kind: stepKind, name: basesNote, key: b.want, make: func(ctx context.Context) error { return s.prime(ctx, src.decl, src.folders) }}
}

// prime runs setup once, in a member like the tools member, with the checkout read-only, no service there and the bases its
// own, so what setup makes is in the bases and nowhere else. Each volume's folder is made in the checkout first: a read-only checkout
// cannot take a mount point.
func (s *System) prime(ctx context.Context, decl declaration.Declaration, folders []string) error {
	spec, err := s.toolsSpec(decl, folders)
	if err != nil {
		return err
	}
	for _, v := range spec.Volumes {
		if err := os.MkdirAll(v.Path, 0o755); err != nil {
			return err
		}
	}
	spec.Name, spec.Aliases, spec.Once, spec.Placement = s.spec.Name+"-prime", nil, true, s.placed
	spec.Labels = s.labels("prime")
	spec.Command = []string{"sh", "-c", "cd " + shellQuote(s.spec.Checkout) + " && " + decl.Tools.Setup}
	for i := range spec.Mounts {
		spec.Mounts[i].ReadOnly = true
	}
	_, err = s.call(ctx, runArgs(spec)...)
	if ctx.Err() != nil {
		return fmt.Errorf("up: ran past its limit at setup: %w", ctx.Err())
	}
	if err != nil {
		fmt.Fprintf(s.out(), "crate: setup did not fill its volumes from a read-only checkout with no service there, so it runs in each %s: %v\n", s.kind, err)
		for _, v := range spec.Volumes { // what it left in them is no whole setup
			if _, err := s.call(ctx, "volume", "rm", v.Name); err != nil {
				return err
			}
		}
		return errRefused
	}
	return nil
}
