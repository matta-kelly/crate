package gate

import (
	"os"
	"strings"
	"testing"
)

// A lock another run holds is "not free", and no error; one that cannot be taken at all is an error that names it.
func TestALockIsFreeHeldOrAnError(t *testing.T) {
	f := newFixture(t, "")
	if err := os.MkdirAll(f.repo.state("ship"), 0o755); err != nil {
		t.Fatal(err)
	}
	unlock, err := f.repo.lock("ship/ship.lock")
	if err != nil {
		t.Fatal(err)
	}
	if _, free, err := f.repo.tryLock("ship/ship.lock"); free || err != nil {
		t.Errorf("a held lock: expected it not free and no error, got %v, %v", free, err)
	}
	unlock()
	again, free, err := f.repo.tryLock("ship/ship.lock")
	if !free || err != nil {
		t.Fatalf("a lock let go: expected it free, got %v, %v", free, err)
	}
	again()
	if err := os.Mkdir(f.repo.state("worker.lock"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, free, err := f.repo.tryLock("worker.lock"); free || err == nil || !strings.Contains(err.Error(), f.repo.state("worker.lock")) {
		t.Errorf("a lock that cannot be opened: expected an error that names it, got %v, %v", free, err)
	}
}
