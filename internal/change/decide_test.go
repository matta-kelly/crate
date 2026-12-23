package change

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
)

// What the timer does with a change, for each state it can find one in. The answers are the design's: a stop needs a good
// guess, a removal a week without a folder, and what is not known stops and removes nothing.
func TestTheTimerStopsOnAGuessAndRemovesOnlyAfterAWeekWithNoFolder(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) Fact[time.Time] { return Known(now.Add(-d)) }
	no := errors.New("the disk is away")
	never := Gone[time.Time]()
	lost := Unknown[time.Time](no)
	hour, day, week := time.Hour, limit.Quiet(), limit.Absent()
	here, away, unread := Known("/w/a"), Gone[string](), Unknown[string](no)
	runs, still, unseen := Known(true), Known(false), Unknown[bool](no)

	rows := []struct {
		name string
		f    Facts
		want []Do
	}{
		{"in use", Facts{Folder: here, Used: ago(hour), Edited: ago(hour), Absent: never, Running: runs}, nil},
		{"just short of a day quiet", Facts{Folder: here, Used: ago(day - 1), Edited: ago(week), Absent: never, Running: runs}, nil},
		{"quiet for a day", Facts{Folder: here, Used: ago(day), Edited: ago(day), Absent: never, Running: runs}, []Do{Stop}},
		{"not used for a week, edited now", Facts{Folder: here, Used: ago(week), Edited: ago(0), Absent: never, Running: runs}, nil},
		{"quiet for a week, and stopped", Facts{Folder: here, Used: ago(week), Edited: ago(week), Absent: never, Running: still}, nil},
		{"no folder, first seen", Facts{Folder: away, Used: ago(hour), Edited: lost, Absent: never, Running: runs}, []Do{NoteAbsent, Stop}},
		{"no folder, just short of a week", Facts{Folder: away, Used: ago(hour), Edited: lost, Absent: ago(week - 1), Running: still}, nil},
		{"no folder, started again by hand", Facts{Folder: away, Used: ago(hour), Edited: lost, Absent: ago(hour), Running: runs}, []Do{Stop}},
		{"no folder for a week", Facts{Folder: away, Used: ago(week), Edited: lost, Absent: ago(week), Running: still}, []Do{Remove}},
		{"no folder for a week, and runs", Facts{Folder: away, Used: ago(week), Edited: lost, Absent: ago(week), Running: runs}, []Do{Remove}},
		{"its folder is back after a week", Facts{Folder: here, Used: ago(hour), Edited: ago(hour), Absent: ago(week), Running: runs}, []Do{ClearAbsent}},
		{"the disk not read, after a week", Facts{Folder: unread, Used: ago(week), Edited: lost, Absent: ago(week), Running: runs}, []Do{ClearAbsent}},
		{"the disk not read", Facts{Folder: unread, Used: ago(week), Edited: lost, Absent: never, Running: runs}, nil},
		{"the absence not read", Facts{Folder: away, Used: ago(week), Edited: lost, Absent: lost, Running: still}, nil},
		{"podman not read", Facts{Folder: here, Used: ago(week), Edited: ago(week), Absent: never, Running: unseen}, nil},
		{"the last use not read", Facts{Folder: here, Used: lost, Edited: ago(week), Absent: never, Running: runs}, nil},
		{"the last edit not read", Facts{Folder: here, Used: ago(week), Edited: lost, Absent: never, Running: runs}, nil},
		{"nothing read", Facts{}, nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			row.f.ID = "00000000000000aa"
			var got []Do
			for _, a := range Decide(row.f, now) {
				got = append(got, a.Do)
				id, _, err := a.Proof.For()
				if (a.Do == Remove) != (err == nil && id == row.f.ID) {
					t.Errorf("%v: its proof is for %q (%v)", a.Do, id, err)
				}
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("expected %v, got %v", row.want, got)
			}
		})
	}
	if got := Decide(Facts{Folder: away, Absent: ago(week), Running: runs}, now); got != nil {
		t.Errorf("what has no id: expected nothing, got %v", got)
	}
}

// A land ends a change only when the commit it sent is on main, the folder is still at it, and nothing is unsaved.
func TestALandEndsOnlyWhatLandedWhole(t *testing.T) {
	id := ID("00000000000000aa")
	clean := Known([]string(nil))
	rows := []struct {
		name    string
		id      ID
		sent    string
		onMain  bool
		head    string
		unsaved Fact[[]string]
		ends    bool
	}{
		{"landed whole", id, "abc", true, "abc", clean, true},
		{"not landed", id, "abc", false, "abc", clean, false},
		{"a later commit", id, "abc", true, "def", clean, false},
		{"an unsaved file", id, "abc", true, "abc", Known([]string{"?? a"}), false},
		{"unsaved not read", id, "abc", true, "abc", Fact[[]string]{}, false},
		{"nothing sent", id, "", true, "", clean, false},
		{"no id", "", "abc", true, "abc", clean, false},
	}
	for _, row := range rows {
		proof, err := Landed(row.id, row.sent, row.onMain, row.head, row.unsaved)
		_, _, none := proof.For()
		if (err == nil) != row.ends || (none == nil) != row.ends {
			t.Errorf("%s: expected ends %v, got %v, %v", row.name, row.ends, err, none)
		}
	}
	if _, _, err := (Ended{}).For(); err == nil {
		t.Error("the zero proof is for a change")
	}
}
