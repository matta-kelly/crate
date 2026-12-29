package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Events: crate says on this server what it did, for whoever watches, so the step that follows need not wait for its
// timer. Each event is a file under $XDG_RUNTIME_DIR/crate/events (/run/user/<uid> when unset) that crate writes a
// line to, "<repo> <commit> <time>", each time it happens; a systemd path unit that watches the file starts what
// follows. Nothing waits on an event, and none is needed: each watcher's timer still runs.
//   - published: a release is whole in its registry, so an update bot can propose it. Said once, after the last push: for
//     all the apps a new main publishes, for its declared images, for its declared artifacts, and for crate's own release
//   - mirrored-<repo>: the repo's main went to its GitHub copy, so a node that pulls it can sync
//   - stale: a head from the intake did not apply on the repo's main, so its update bot can make its branch again from
//     the new main now, not at its next pass
const (
	EventPublished = "published"
	eventMirrored  = "mirrored-"
	EventStale     = "stale"
)

// EventsEnv names another folder for the events, for a test, whose events no watcher may see.
const EventsEnv = "CRATE_EVENTS"

// EventsDir is the folder of crate's events: $CRATE_EVENTS when set, else under the runtime folder.
func EventsDir() string {
	if dir := os.Getenv(EventsEnv); dir != "" {
		return dir
	}
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		runtime = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	return filepath.Join(runtime, "crate", "events")
}

// event writes the event name for the repo's commit.
func (r *Repo) event(name, commit string) { Event(r.Name(), name, commit) }

// Event writes the event name for repo's commit, in the caller's own events folder: crate's server verbs, and crate's
// own release. A write that fails is no error of the step that made it: the watcher's timer covers it.
func Event(repo, name, commit string) {
	writeEvent(name, fmt.Sprintf("%s %s %s", repo, commit, time.Now().UTC().Format(time.RFC3339)))
}

// writeEvent writes line as the event name's file. A write that fails is no error: the watcher's timer covers it.
func writeEvent(name, line string) {
	dir := EventsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, name), []byte(line+"\n"), 0o644)
}
