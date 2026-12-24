package change_test

import (
	"context"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/change"
)

// What the timer does with a change, for each state it can find one in: a stop needs a good guess, a removal a week with
// no folder, and what was not read stops and removes nothing.
func TestTheTimerStopsOnAGuessAndRemovesOnlyAfterAWeekWithNoFolder(t *testing.T) {
	const hour, day, week = time.Hour, 24 * time.Hour, 7 * 24 * time.Hour
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	never := time.Time{}
	for _, row := range []struct {
		name   string
		f      change.Facts
		do     change.Do
		absent time.Time // kept for the next look
	}{
		{"in use", change.Facts{There: true, Last: ago(hour), Running: true}, change.Nothing, never},
		{"just short of a day quiet", change.Facts{There: true, Last: ago(day - 1), Running: true}, change.Nothing, never},
		{"quiet for a day", change.Facts{There: true, Last: ago(day), Running: true}, change.Stop, never},
		{"quiet for weeks, and stopped", change.Facts{There: true, Last: ago(9 * week)}, change.Nothing, never},
		{"the last use not read", change.Facts{There: true, Running: true}, change.Nothing, never},
		{"what a killed check left", change.Facts{There: true, Dead: true, Last: ago(0), Running: true}, change.Remove, never},
		{"the disk not read, after a killed check", change.Facts{Dead: true}, change.Nothing, never},
		{"no folder, first seen", change.Facts{Gone: true, Running: true}, change.Stop, now},
		{"no folder, just short of a week", change.Facts{Gone: true, Absent: ago(week - 1), Looked: ago(hour)}, change.Nothing, ago(week - 1)},
		{"no folder, and started again", change.Facts{Gone: true, Absent: ago(hour), Looked: ago(hour), Running: true}, change.Stop, ago(hour)},
		{"no folder for a week", change.Facts{Gone: true, Absent: ago(week), Looked: ago(hour)}, change.Remove, ago(week)},
		{"no folder for a week, and it runs", change.Facts{Gone: true, Absent: ago(week), Looked: ago(hour), Running: true}, change.Remove, ago(week)},
		{"no folder for a week, of two looks", change.Facts{Gone: true, Absent: ago(week), Looked: ago(day + 1)}, change.Nothing, now},
		{"no folder for a week, and a look from after now", change.Facts{Gone: true, Absent: ago(week), Looked: ago(-hour)}, change.Nothing, now},
		{"its folder is back after a week", change.Facts{There: true, Last: ago(hour), Absent: ago(week), Running: true}, change.Nothing, never},
		{"the disk not read, after a week", change.Facts{Absent: ago(week), Looked: ago(hour), Running: true}, change.Nothing, ago(week)},
		{"nothing read", change.Facts{}, change.Nothing, never},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			row.f.Folder = "/w/a"
			a := change.Decide(row.f, now)
			if a.Do != row.do || !a.Absent.Equal(row.absent) {
				t.Errorf("expected %s with absent %v, got %s with %v (%s)", row.do, row.absent, a.Do, a.Absent, a.Why)
			}
			held := hold(t, row.f.Folder, true)
			if err := a.Proof.Of(held); (err == nil) != (row.do == change.Remove) {
				t.Errorf("%s came with a proof that says %v", a.Do, err)
			}
		})
	}
	if a := change.Decide(change.Facts{Gone: true, Absent: ago(week), Looked: ago(hour), Running: true}, now); a.Do != change.Nothing {
		t.Errorf("what has no path: expected nothing, got %s", a.Do)
	}
}

// A proof is for the one change it was made for, in the hand of one who is alone in it.
func TestAProofIsForTheChangeHeldAlone(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const id, other = "/w/a", "/w/b"
	alone := hold(t, id, true)
	shared, err := change.Hold(context.Background(), other, "another", false)
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Release()
	for name, c := range map[string]struct {
		proof change.Ended
		held  *change.Held
		ok    bool
	}{
		"the change held":      {change.Asked(id), alone, true},
		"another change":       {change.Asked(other), alone, false},
		"beside other holders": {change.Asked(other), shared, false},
		"the zero proof":       {change.Ended{}, alone, false},
		"no folder":            {change.Asked(""), alone, false},
		"nothing held":         {change.Asked(id), nil, false},
		"the zero hold":        {change.Asked(""), &change.Held{}, false},
	} {
		if err := c.proof.Of(c.held); (err == nil) != c.ok {
			t.Errorf("%s: expected ok %v, got %v", name, c.ok, err)
		}
	}
	if err := alone.Share(); err != nil {
		t.Fatal(err)
	}
	if change.Asked(id).Of(alone) == nil {
		t.Error("one who was alone, and is no longer, may still remove")
	}
}

func hold(t *testing.T, folder string, alone bool) *change.Held {
	t.Helper()
	held, err := change.Hold(context.Background(), folder, "name", alone)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(held.Release)
	return held
}
