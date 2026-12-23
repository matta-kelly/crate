// Package change is what crate knows of one change, by its id: where its folder is, whether anything in it is unsaved,
// who uses it now, and what may be done with what it runs. It reads git and its own small state, and nothing of podman.
package change

import (
	"errors"
	"fmt"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
)

// Fact is one thing read: Known with its value, Gone when the read worked and it is not there, or Unknown. The zero
// Fact is Unknown, so a fact nobody read changes nothing.
type Fact[T any] struct {
	state state
	value T
	why   string
}

type state int

const (
	unknown state = iota
	known
	gone
)

// Known is a fact that was read.
func Known[T any](value T) Fact[T] { return Fact[T]{state: known, value: value} }

// Gone is a thing that is not there, by a read that worked.
func Gone[T any]() Fact[T] { return Fact[T]{state: gone} }

// Unknown is a read that failed, and why.
func Unknown[T any](err error) Fact[T] { return Fact[T]{why: err.Error()} }

// Get is the value, and whether it is known.
func (f Fact[T]) Get() (T, bool) { return f.value, f.state == known }

// IsGone says the read worked and the thing is not there.
func (f Fact[T]) IsGone() bool { return f.state == gone }

func (f Fact[T]) String() string {
	switch f.state {
	case known:
		return fmt.Sprint(f.value)
	case gone:
		return "gone"
	}
	return "unknown (" + f.why + ")"
}

// Facts is one change as it is now. No fact is read from another.
type Facts struct {
	ID      ID
	Folder  Fact[string]    // where it is on the disk
	Used    Fact[time.Time] // its last up, run, or start
	Edited  Fact[time.Time] // the last edit of a file git tracks in it
	Absent  Fact[time.Time] // since when, without a break, crate has found no folder of it
	Running Fact[bool]      // whether anything of it runs
}

// Do is one thing to do.
type Do int

const (
	Nothing Do = iota
	Stop
	NoteAbsent  // write down that it has no folder, from now
	ClearAbsent // it has one, or that is not known: the week has a break
	Remove
)

func (d Do) String() string {
	return [...]string{"nothing", "stop", "note absent", "clear absent", "remove"}[d]
}

// Action is one thing to do, and why. A Remove carries its proof.
type Action struct {
	Do    Do
	Why   string
	Proof Ended
}

// Decide is what the timer does with a change: it stops what is quiet or has no folder, and removes only what has had no
// folder for limit.Absent. A fact that is not known never stops or removes.
func Decide(f Facts, now time.Time) []Action {
	if f.ID == "" {
		return nil
	}
	var actions []Action
	since, wasAbsent := f.Absent.Get()
	switch {
	case !f.Folder.IsGone() && wasAbsent:
		actions = append(actions, Action{Do: ClearAbsent, Why: "its folder is " + f.Folder.String()})
	case f.Folder.IsGone() && f.Absent.IsGone():
		actions = append(actions, Action{Do: NoteAbsent, Why: "it has no folder"})
	case f.Folder.IsGone() && wasAbsent && now.Sub(since) >= limit.Absent():
		why := fmt.Sprintf("it has had no folder since %s", since.Format(time.RFC3339))
		return []Action{{Do: Remove, Why: why, Proof: Ended{id: f.ID, why: why}}}
	}
	if running, _ := f.Running.Get(); !running {
		return actions
	}
	if f.Folder.IsGone() {
		return append(actions, Action{Do: Stop, Why: "it has no folder"})
	}
	used, ok1 := f.Used.Get()
	edited, ok2 := f.Edited.Get()
	if ok1 && ok2 && now.Sub(used) >= limit.Quiet() && now.Sub(edited) >= limit.Quiet() {
		return append(actions, Action{Do: Stop, Why: fmt.Sprintf("last used %s, last edited %s", used.Format(time.RFC3339), edited.Format(time.RFC3339))})
	}
	return actions
}

// Ended is the proof that a change ended, which every removal takes, and names the one id it is for. Only this package
// makes one. The zero Ended is for no id, so it removes nothing.
type Ended struct {
	id  ID
	why string
}

// For is the id that ended, and why. The zero Ended is an error.
func (e Ended) For() (ID, string, error) {
	if e.id == "" {
		return "", "", errors.New("nothing proves that this change ended, so nothing of it is removed")
	}
	return e.id, e.why, nil
}

// Asked is the proof that the owner asked for the end of the change (crate down).
func Asked(id ID) Ended { return Ended{id: id, why: "its owner asked"} }

// Landed is the proof that a change landed whole: the commit it sent is on main, its folder is still at that commit, and
// nothing in it is unsaved. Else the error says what it still holds.
func Landed(id ID, sent string, onMain bool, head string, unsaved Fact[[]string]) (Ended, error) {
	left, ok := unsaved.Get()
	switch {
	case id == "" || sent == "":
		return Ended{}, errors.New("no commit of it was sent")
	case !onMain:
		return Ended{}, fmt.Errorf("%.7s is not on main", sent)
	case head != sent:
		return Ended{}, fmt.Errorf("it is at %.7s, and %.7s is what landed", head, sent)
	case !ok:
		return Ended{}, fmt.Errorf("whether anything is unsaved is %v", unsaved)
	case len(left) > 0:
		return Ended{}, &Unsaved{Left: left}
	}
	return Ended{id: id, why: fmt.Sprintf("%.7s landed", sent)}, nil
}

// Unsaved is what a folder holds that is nowhere else.
type Unsaved struct{ Left []string }

func (u *Unsaved) Error() string {
	const most = 5
	text := "it holds "
	for i, l := range u.Left {
		if i == most {
			return text + fmt.Sprintf(", and %d more", len(u.Left)-most)
		}
		if i > 0 {
			text += ", "
		}
		text += l
	}
	return text
}
