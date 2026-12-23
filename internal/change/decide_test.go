package change

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
)

// What the timer does with a change, for each state it can find one in. The answers are the design's: a stop needs a good
// guess, a removal a week in no worktree list, and what is not known changes nothing.
func TestTheTimerStopsOnAGuessAndRemovesOnlyAfterAWeekInNoList(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) Fact[time.Time] { return Known(now.Add(-d)) }
	no := errors.New("the disk is away")
	never := Gone[time.Time]()
	hour, week := time.Hour, limit.Absent()
	here, away, lost := Known("/w/a"), Gone[string](), Unknown[string](no)
	listed, unlisted, unread := Known(true), Gone[bool](), Unknown[bool](no)
	runs, still, unseen := Known(true), Known(false), Unknown[bool](no)
	used := ago(hour)

	rows := []struct {
		name string
		f    Facts
		want []Do
	}{
		{"in use", Facts{Listed: listed, Folder: here, Used: used, Absent: never, Running: runs}, nil},
		{"just short of a day quiet", Facts{Listed: listed, Folder: here, Used: ago(24*hour - 1), Absent: never, Running: runs}, nil},
		{"quiet for a day", Facts{Listed: listed, Folder: here, Used: ago(24 * hour), Absent: never, Running: runs}, []Do{Stop}},
		{"quiet for a year, and stopped", Facts{Listed: listed, Folder: here, Used: ago(9000 * hour), Absent: never, Running: still}, nil},
		{"moved or deleted by hand", Facts{Listed: listed, Folder: away, Used: used, Absent: never, Running: runs}, []Do{Stop}},
		{"deleted by hand a year ago, still listed", Facts{Listed: listed, Folder: away, Used: ago(9000 * hour), Absent: never, Running: still}, nil},
		{"in no list, first seen", Facts{Listed: unlisted, Folder: away, Used: used, Absent: never, Running: runs}, []Do{NoteAbsent, Stop}},
		{"in no list, just short of a week", Facts{Listed: unlisted, Folder: away, Used: used, Absent: ago(week - 1), Running: still}, nil},
		{"in no list for a week", Facts{Listed: unlisted, Folder: away, Used: used, Absent: ago(week), Running: still}, []Do{Remove}},
		{"in no list for a week, and runs", Facts{Listed: unlisted, Folder: away, Used: used, Absent: ago(week), Running: runs}, []Do{Remove}},
		{"back in the list after a week", Facts{Listed: listed, Folder: here, Used: used, Absent: ago(week), Running: runs}, []Do{ClearAbsent}},
		{"the list not read, absent for a week", Facts{Listed: unread, Folder: lost, Used: used, Absent: ago(week), Running: runs}, nil},
		{"the absence not read", Facts{Listed: unlisted, Folder: away, Used: used, Absent: Unknown[time.Time](no), Running: still}, nil},
		{"the folder not read", Facts{Listed: listed, Folder: lost, Used: used, Absent: never, Running: runs}, nil},
		{"podman not read", Facts{Listed: listed, Folder: away, Used: ago(48 * hour), Absent: never, Running: unseen}, nil},
		{"the last use not read", Facts{Listed: listed, Folder: here, Used: Unknown[time.Time](no), Absent: never, Running: runs}, nil},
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
	if got := Decide(Facts{Listed: unlisted, Absent: ago(week), Running: runs}, now); got != nil {
		t.Errorf("what has no id: expected nothing, got %v", got)
	}
}

// Every mix of facts: a removal comes only from a list that was read, does not have the id, and has not had it for a
// week.
func TestNoOtherMixOfFactsRemoves(t *testing.T) {
	now := time.Now()
	no := errors.New("no answer")
	bools := []Fact[bool]{{}, Unknown[bool](no), Gone[bool](), Known(true), Known(false)}
	folders := []Fact[string]{{}, Gone[string](), Known("/w/a")}
	times := []Fact[time.Time]{{}, Gone[time.Time](), Known(now), Known(now.Add(-limit.Absent())), Known(now.Add(limit.Absent()))}
	removed := 0
	for _, listed := range bools {
		for _, running := range bools {
			for _, folder := range folders {
				for _, used := range times {
					for _, absent := range times {
						for _, a := range Decide(Facts{"00000000000000aa", listed, folder, used, absent, running}, now) {
							if a.Do != Remove {
								continue
							}
							removed++
							if since, ok := absent.Get(); !listed.IsGone() || !ok || now.Sub(since) < limit.Absent() {
								t.Errorf("removed with listed %v, absent %v", listed, absent)
							}
						}
					}
				}
			}
		}
	}
	if removed == 0 {
		t.Error("no mix removed anything, so this shows nothing")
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
