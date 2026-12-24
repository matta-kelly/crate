package machine_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/machine"
)

// places is a machine of these counts, whose state is the test's own.
func places(t *testing.T, check, postsubmit, attempt string) machine.Machine {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "machine.toml")
	writeText(t, file, "[count]\ncheck = "+check+"\npostsubmit = "+postsubmit+"\nattempt = "+attempt+"\n")
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("CRATE_MACHINE", file)
	return machine.Default()
}

// hold asks for a place for a tenth of a second.
func hold(m machine.Machine, kind, system string, stays bool) (release func(), left string, err error) {
	soon, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	return m.Hold(soon, kind, system, "/w/"+system, func(string) bool { return stays })
}

// A kind has as many places as the machine file counts, and each kind its own. One more system waits, and is told for what.
// Once a place is free, the next one is told the folder of who was in it.
func TestAKindHasAsManyPlacesAsItsCount(t *testing.T) {
	m := places(t, "2", "1", "1")
	free := map[string]func(){}
	for system, kind := range map[string]string{"a": machine.Check, "b": machine.Check, "p": machine.Postsubmit, "t": machine.Attempt} {
		release, left, err := hold(m, kind, system, false)
		if err != nil || left != "" {
			t.Fatalf("%s: %q, %v", system, left, err)
		}
		free[system] = release
	}
	_, _, err := hold(m, machine.Check, "c", false)
	if err == nil || !strings.HasPrefix(err.Error(), "machine: hold check: count 2, limit 1h0m0s: held by ") || !strings.Contains(err.Error(), "a") || !strings.Contains(err.Error(), "b") {
		t.Errorf("a third check: %v", err)
	}
	free["b"]()
	if release, left, err := hold(m, machine.Check, "c", false); err != nil || left != "/w/b" {
		t.Errorf("a third check, with a place free: %q, %v", left, err)
	} else {
		release()
	}
}

// A place that nobody locks is taken all the same while its last folder stays there, and that folder finds it again.
func TestAPlaceIsTakenWhileItsFolderStays(t *testing.T) {
	m := places(t, "1", "1", "2")
	for range 2 { // the second time it finds the same place, or b would have none
		release, _, err := hold(m, machine.Attempt, "a", true)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	if _, _, err := hold(m, machine.Attempt, "b", true); err != nil {
		t.Errorf("the second place: %v", err)
	}
	if _, _, err := hold(m, machine.Attempt, "c", true); err == nil {
		t.Error("a third attempt got a place of one that stays")
	}
	if _, left, err := hold(m, machine.Attempt, "c", false); err != nil || left != "/w/a" {
		t.Errorf("the place of one that is over: %q, %v", left, err)
	}
}

// Of many that ask at once, no more have a place than there are, and one that is killed frees its own.
func TestAHolderThatDiesFreesItsPlace(t *testing.T) {
	f := newFixture(t, 1, 1, 1)
	hs := map[string]*helperProc{}
	for _, label := range []string{"a", "b", "c", "d"} {
		hs[label] = f.startHelper("hold", machine.Check, f.system(label), scaleFast)
	}
	held := ""
	for label, h := range hs {
		if strings.HasPrefix(h.waitOut(t, 30*time.Second), "ok") {
			held += label
		}
	}
	if len(held) != 1 {
		t.Fatalf("one place, and it is held by %q", held)
	}
	if err := hs[held].cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	hs[held].waitExit(t, 30*time.Second)
	next := f.startHelper("hold", machine.Check, f.system("next"), scaleFast)
	if out := next.waitOut(t, 30*time.Second); !strings.HasPrefix(out, "ok") {
		t.Errorf("the place of one that was killed: %s", out)
	}
	_ = next.cmd.Process.Kill()
}
