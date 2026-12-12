package machine_test

// The slot lock: the lock of a kind's slot folder is short and holds no call of the engine. A podman call can wait on
// the engine's own store lock as long as another process holds it, and every Hold of the kind waits on this lock.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scaleThird divides every limit by three: a podman call stops at 10 s, the slot lock waits 3 s, a Hold waits 20 min.
const scaleThird = "CRATE_LIMIT_SCALE=3"

// While one Hold waits for the engine's answer about a held network, another Hold of the kind takes its slot.
func TestAHoldWaitingForTheEngineDoesNotHoldTheSlotLock(t *testing.T) {
	f := newFixture(t, 3, 1, 1)
	first := f.system("a")
	releaseFirst := f.absent()
	h1 := f.startHelper("hold-bind", "check", first, "HELPER_NETWORK="+first, "HELPER_RELEASE="+releaseFirst)
	f.networks = append(f.networks, first)
	requireHeld(t, h1.waitOut(t, 30*time.Second), "the first holder")

	// the first `network exists` call hangs, as when the engine's store is held; each later one answers at once
	marker := filepath.Join(t.TempDir(), "asked")
	stub := fmt.Sprintf("#!/bin/sh\nif [ \"$1 $2\" = \"network exists\" ] && mkdir %s 2>/dev/null; then sleep 60; fi\nexit 0\n", marker)
	path := f.pathWith(map[string]string{"podman": stub})

	releaseB := f.absent()
	hB := f.startHelper("hold", "check", f.system("b"), append(path, scaleThird, "HELPER_RELEASE="+releaseB)...)
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the second Hold: expected it to ask the engine about the first network")
		}
		time.Sleep(20 * time.Millisecond)
	}

	releaseC := f.absent()
	hC := f.startHelper("hold", "check", f.system("c"), append(path, scaleThird, "HELPER_RELEASE="+releaseC)...)
	out := hC.waitOut(t, 8*time.Second)
	if _, err := os.Stat(hB.out); err == nil {
		t.Errorf("the second Hold answered before its engine call ended: the test did not hold it")
	}
	requireHeld(t, out, "a third Hold while the second waits for the engine")

	for _, r := range []string{releaseB, releaseC, releaseFirst} {
		writeFile(t, r)
	}
	hB.waitExit(t, 30*time.Second)
	hC.waitExit(t, 30*time.Second)
	h1.waitExit(t, 30*time.Second)
}

// A slot is removed only when its record is still the one judged free: a record another holder wrote in the engine
// call's time stays.
func TestASlotIsRemovedOnlyWhileItsRecordIsTheOneJudgedFree(t *testing.T) {
	f := newFixture(t, 1, 1, 1)
	dir := f.slotDir("check")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	start := selfStart(t)
	slot := filepath.Join(dir, "slot-judged")
	bound := fmt.Sprintf("system=%s\npid=%d\nstart=%s\nbound=true\n", f.system("old"), os.Getpid(), start)
	if err := os.WriteFile(slot, []byte(bound), 0o600); err != nil {
		t.Fatal(err)
	}

	// the engine says the network of the record is gone, but only after the test wrote another record
	asked, proceed := filepath.Join(t.TempDir(), "asked"), filepath.Join(t.TempDir(), "go")
	stub := fmt.Sprintf("#!/bin/sh\nif [ \"$1 $2\" = \"network exists\" ]; then : > %s; while [ ! -e %s ]; do sleep 0.05; done; exit 1; fi\nexit 0\n", asked, proceed)
	path := f.pathWith(map[string]string{"podman": stub})
	h := f.startHelper("hold", "check", f.system("new"), append(path, scaleFast, "HELPER_RELEASE="+f.absent())...)
	for i := 0; ; i++ {
		if _, err := os.Stat(asked); err == nil {
			break
		}
		if i > 1000 {
			t.Fatal("the Hold: expected it to ask the engine about the network")
		}
		time.Sleep(20 * time.Millisecond)
	}
	other := fmt.Sprintf("system=%s\npid=%d\nstart=%s\nbound=false\n", f.system("other"), os.Getpid(), start)
	if err := os.WriteFile(slot, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, proceed)

	out := h.waitOut(t, 30*time.Second)
	if strings.HasPrefix(out, "ok ") {
		t.Errorf("the Hold: expected the other holder's slot to stay and the only slot to stay taken, got %q", out)
	}
	got, err := os.ReadFile(slot)
	if err != nil || string(got) != other {
		t.Errorf("the slot of a record written after it was judged: expected it kept as written, got %q, %v", got, err)
	}
	h.waitExit(t, 30*time.Second)
}

// Callers that start together never both take the last slot.
func TestCallersThatStartTogetherNeverBothTakeTheLastSlot(t *testing.T) {
	f := newFixture(t, 1, 1, 1)
	release := f.absent()
	var hs []*helperProc
	for _, label := range []string{"a", "b", "c", "d", "e"} {
		hs = append(hs, f.startHelper("hold", "check", f.system(label), "HELPER_RELEASE="+release, scaleFast))
	}
	held := 0
	for _, h := range hs {
		if strings.HasPrefix(h.waitOut(t, 30*time.Second), "ok ") {
			held++
		}
	}
	if held != 1 {
		t.Errorf("five Holds at check = 1: expected one to hold, %d did", held)
	}
	writeFile(t, release)
	for _, h := range hs {
		h.waitExit(t, 30*time.Second)
	}
}

// selfStart is field 22 of this process's stat: the start a slot record names.
func selfStart(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	fields := strings.Fields(text[strings.LastIndex(text, ")")+1:])
	return fields[19]
}
