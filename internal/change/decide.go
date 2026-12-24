package change

import (
	"cmp"
	"errors"
	"fmt"
	"time"
)

// quiet is how long nobody uses or edits a change before it stops, absent how long it has no folder before it goes, and
// apart the most time between two looks of that week: past it, nobody looked, and the folder may have been there.
const quiet, absent, apart = 24 * time.Hour, 7 * 24 * time.Hour, 24 * time.Hour

// Facts is one change as it was read. What was not read is zero, and changes nothing: neither There nor Gone is a folder
// that nobody could look for.
type Facts struct {
	Folder         string    // the change
	There, Gone    bool      // the disk answered, and its folder is at its path, or is not
	Running        bool      // something of it runs
	Dead           bool      // it is a check of the queue's that did not end, and nobody is in it
	Last           time.Time // its last use, or the last edit of its files
	Absent, Looked time.Time // the first and the last look, in a row, that found no folder
}

// Do is what the timer does with what a change runs.
type Do string

const Nothing, Stop, Remove Do = "nothing", "stop", "remove"

// Action is what to do and why, with the proof that a Remove needs. Absent and Looked are kept for the next look.
type Action struct {
	Do             Do
	Why            string
	Proof          Ended
	Absent, Looked time.Time
}

// Decide is what the timer does with a change. A wrong stop costs seconds, so a guess is enough. A removal is a week later.
func Decide(f Facts, now time.Time) Action {
	switch {
	case f.Folder == "" || !f.There && !f.Gone:
		return Action{Do: Nothing, Why: "whether its folder is there is not known: a disk may not be. If it is gone for good, crate down " + f.Folder + " ends it", Absent: f.Absent, Looked: f.Looked}
	case f.Dead:
		return Action{Do: Remove, Why: "it is what a check that was killed left", Proof: Ended{folder: f.Folder}}
	case !f.Gone && f.Running && !f.Last.IsZero() && now.Sub(f.Last) >= quiet:
		return Action{Do: Stop, Why: "nobody uses or edits it"}
	case !f.Gone:
		return Action{Do: Nothing}
	}
	if now.Sub(f.Looked) > apart || now.Before(f.Looked) {
		f.Absent = now
	}
	a := Action{Do: Nothing, Absent: cmp.Or(f.Absent, now), Looked: now}
	a.Why = "it has had no folder since " + a.Absent.Format(time.RFC3339)
	if now.Sub(a.Absent) >= absent {
		a.Do, a.Proof = Remove, Ended{folder: f.Folder}
	} else if f.Running {
		a.Do = Stop
	}
	return a
}

// Next is what the timer does with the change next, and when, if nobody uses or edits it until then.
func (f Facts) Next(now time.Time) (Do, time.Time) {
	switch a := Decide(f, now); {
	case a.Do != Nothing:
		return a.Do, now
	case f.There && f.Running && !f.Last.IsZero():
		return Stop, f.Last.Add(quiet)
	case f.Gone:
		return Remove, a.Absent.Add(absent)
	}
	return Nothing, time.Time{}
}

// Ended is the proof that a change ended, and every removal takes one. Only this package makes one: Decide after a week
// with no folder, Asked and Left for the owner, Landed for a change that is whole on main. The zero Ended proves nothing.
type Ended struct {
	folder, sent string   // sent is the commit that landed, "" when none did: then the folder never goes
	left         []string // the commits that nothing but the landed folder holds
}

// Asked is the proof that the owner asked for the end of the change.
func Asked(folder string) Ended { return Ended{folder: folder} }

// Left is the proof that the owner asked for it from outside, when no folder is at its path.
func Left(folder string) (Ended, error) {
	if there, err := There(folder); err != nil || there {
		return Ended{}, errors.Join(err, fmt.Errorf("a folder is at %s, or it cannot be read: only crate down in it ends what it runs", folder))
	}
	return Asked(folder), nil
}

// Of refuses a proof that is not of the change held, and a holder who is not alone in it.
func (e Ended) Of(h *Held) error {
	if e.folder == "" || h == nil || h.Folder != e.folder || !h.alone {
		return fmt.Errorf("nothing is removed: the proof is for change %q, and it must be the one held, by one who is alone in it", e.folder)
	}
	return nil
}
