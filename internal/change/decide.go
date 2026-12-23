package change

import (
	"cmp"
	"fmt"
	"time"
)

// quiet is how long nobody uses or edits a change before it stops, absent how long it has no folder before it goes, and
// apart the most time between two looks of that week: past it, nobody looked, and the folder may have been there.
const quiet, absent, apart = 24 * time.Hour, 7 * 24 * time.Hour, 24 * time.Hour

// Facts is one change as it was read. What was not read is zero, and changes nothing: with no Folder and not Gone, whether
// it has a folder is not known.
type Facts struct {
	ID             ID
	Folder         string    // where it is on the disk
	Gone           bool      // the disk answered, and it is nowhere
	Running        bool      // something of it runs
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
	case f.ID == "" || f.Folder == "" && !f.Gone:
		return Action{Do: Nothing, Why: "whether its folder is there is not known", Absent: f.Absent, Looked: f.Looked}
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
		a.Do, a.Proof = Remove, Ended{f.ID}
	} else if f.Running {
		a.Do = Stop
	}
	return a
}

// Ended is the proof that a change ended, and every removal takes one. Only this package makes one: Decide after a week
// with no folder, Asked for the owner, Landed for a change that is whole on main. The zero Ended proves nothing.
type Ended struct{ id ID }

// Asked is the proof that the owner asked for the end of the change.
func Asked(id ID) Ended { return Ended{id} }

// Of refuses a proof that is not of the change held, and a holder who is not alone in it.
func (e Ended) Of(h *Held) error {
	if e.id == "" || h == nil || h.ID != e.id || !h.alone {
		return fmt.Errorf("nothing is removed: the proof is for change %q, and it must be the one held, by one who is alone in it", e.id)
	}
	return nil
}
