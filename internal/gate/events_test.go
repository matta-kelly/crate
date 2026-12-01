package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An event is a line in its file in the events folder, written again each time it happens.
func TestAnEventIsALineInItsFile(t *testing.T) {
	t.Setenv(EventsEnv, t.TempDir())
	f := newFixture(t, "batch = 1\n")
	f.repo.event(EventPublished, "abc")
	f.repo.event(EventPublished, "def")
	data, err := os.ReadFile(filepath.Join(EventsDir(), EventPublished))
	if err != nil {
		t.Fatal(err)
	}
	if fields := strings.Fields(string(data)); len(fields) != 3 || fields[0] != f.repo.Name() || fields[1] != "def" {
		t.Errorf("the event's line: %q", data)
	}
}

// CRATE_EVENTS moves the events, so a test's runs never reach a watcher's file.
func TestCrateEventsMovesTheEvents(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	dir := filepath.Join(t.TempDir(), "events")
	t.Setenv(EventsEnv, dir)
	Event("repo", EventPublished, "abc")
	if _, err := os.Stat(filepath.Join(dir, EventPublished)); err != nil {
		t.Errorf("the event is not in CRATE_EVENTS: %v", err)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "crate")); err == nil {
		t.Error("the event went to the runtime folder too")
	}
}

// A copy of main to GitHub is the event mirrored-<repo>.
func TestACopyOfMainIsTheEventMirrored(t *testing.T) {
	t.Setenv(EventsEnv, t.TempDir())
	f := newFixture(t, "batch = 1\n")
	github := filepath.Join(t.TempDir(), "github.git")
	f.git(f.client, "init", "-q", "--bare", "-b", "main", github)
	f.git(f.repo.Bare, "remote", "add", "github", github)
	main := f.git(f.repo.Bare, "rev-parse", "main")
	if err := f.repo.CopyMain(main); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(EventsDir(), "mirrored-"+f.repo.Name()))
	if err != nil || !strings.Contains(string(data), main) {
		t.Errorf("mirrored: %q, %v", data, err)
	}
}
