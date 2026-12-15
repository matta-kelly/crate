package system

// A store that is busy does not fail an up. Each lookup of a system (network, container, pod, volume exists, and
// inspect) waits for the store and asks again each time it passes limit.Podman. The stand-in podman waits for its lock,
// the file $LOCK, as a podman does, and answers 1 (no) for a network that is not there.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/process"
)

func busyStore(t *testing.T) (lock, calls string) {
	t.Helper()
	dir := t.TempDir()
	lock, calls = filepath.Join(dir, "lock"), filepath.Join(dir, "calls")
	stub := "#!/bin/sh\necho \"$*\" >>" + calls + "\nwhile [ -e " + lock + " ]; do sleep 0.1; done\n[ \"$1\" = inspect ] && { echo true; exit 0; }\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return lock, calls
}

func TestALookupOfABusyStoreWaitsAndIsNeitherAnErrorNorNo(t *testing.T) {
	lock, calls := busyStore(t)
	t.Setenv("CRATE_LIMIT_SCALE", "30") // an ask is 1 s, and a caller waits 30 s
	go func() { time.Sleep(2500 * time.Millisecond); _ = os.Remove(lock) }()
	s := &System{spec: Spec{Name: "w"}}
	made, err := s.networkExists(context.Background())
	if err != nil || made {
		t.Errorf("expected the answer no, once the store was free, got %v, %v", made, err)
	}
	if data, _ := os.ReadFile(calls); strings.Count(string(data), "network exists w") < 3 {
		t.Errorf("expected the ask made again while the store was busy, got\n%s", data)
	}
	if running, err := s.running(context.Background(), "w-tools"); err != nil || !running {
		t.Errorf("expected inspect to answer true, got %v, %v", running, err)
	}
}

func TestAStoreBusyPastTheCallersTimeIsNotKnownYet(t *testing.T) {
	_, _ = busyStore(t)
	t.Setenv("CRATE_LIMIT_SCALE", "900")
	s := &System{spec: Spec{Name: "w"}}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if _, err := s.networkExists(ctx); !errors.Is(err, process.ErrNotKnown) {
		t.Errorf("expected not known yet, got %v", err)
	}
}

// Made asks the store within a budget of its own, and waits for a store that is busy: it is no failure, and no "no".
func TestMadeWaitsForABusyStore(t *testing.T) {
	lock, _ := busyStore(t)
	t.Setenv("CRATE_LIMIT_SCALE", "30") // an ask is 1 s
	go func() { time.Sleep(2500 * time.Millisecond); _ = os.Remove(lock) }()
	made, err := (&System{spec: Spec{Name: "w"}}).Made()
	if err != nil || made {
		t.Errorf("expected the answer no once the store was free, got %v, %v", made, err)
	}
}

// engineRemote keeps only an answer: a store that is busy for good is not remembered as "not remote", and the ask is made
// outside the lock, within the caller's context, so two callers wait side by side and neither holds the other.
func TestTheEngineIsNeverRememberedAsNotRemoteOnAnAskThatGotNoAnswer(t *testing.T) {
	remoteMu.Lock()
	remoteKnown, remoteIs = false, false
	remoteMu.Unlock()
	t.Setenv("CONTAINER_HOST", "")
	_, _ = busyStore(t)
	t.Setenv("CRATE_LIMIT_SCALE", "900") // an ask is 1 s
	start := time.Now()
	done := make(chan bool, 2)
	for i := 0; i < 2; i++ {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel()
			_, known := engineRemote(ctx)
			done <- known
		}()
	}
	for i := 0; i < 2; i++ {
		if known := <-done; known {
			t.Errorf("expected no answer from a store that is busy")
		}
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("expected the two asks to wait side by side within their own context, took %v", took)
	}
	remoteMu.Lock()
	known := remoteKnown
	remoteMu.Unlock()
	if known {
		t.Errorf("expected no answer kept from an ask that got none")
	}
}

// The run arguments read the answer an up resolved, and never ask: a system that has one does not call podman for it.
func TestRunArgsReadTheEngineAnswerAnUpKept(t *testing.T) {
	t.Setenv("CONTAINER_HOST", "")
	_, calls := busyStore(t)
	if err := os.Remove(filepath.Join(filepath.Dir(calls), "lock")); err != nil {
		t.Fatal(err)
	}
	s := &System{engineKnown: true, engineIs: true}
	if !s.isRemote() {
		t.Errorf("expected the kept answer")
	}
	if data, _ := os.ReadFile(calls); len(data) != 0 {
		t.Errorf("expected no ask of podman, got\n%s", data)
	}
}

// One budget of waiting is a run's: the budget a system keeps from its image and its up is the budget of its down.
func TestADownWaitsWithinTheBudgetOfTheRunThatMadeTheSystem(t *testing.T) {
	s := &System{}
	ctx := s.keepBudget(context.Background())
	if got := process.BudgetOf(s.storeCtx(context.Background())); got == nil || got != process.BudgetOf(ctx) {
		t.Errorf("expected the down to take the budget of the up")
	}
	if process.BudgetOf((&System{}).storeCtx(context.Background())) == nil {
		t.Errorf("expected a system that no run made to take a budget of its own")
	}
}
