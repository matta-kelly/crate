package gate

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/ship"
)

// A side job: one of the five that publish what a green main has (ship, images, artifacts, npm, and the dev image
// cache), each from a process of its own, crate <name> <bare>, so an upload never holds the queue. Its state is in
// <bare>/crate/<name>: what it published, one a line, and run.log, its runs' output; <name>.lock holds one run at a
// time. Each says what work it has (shipWork, imagesWork, ...); how it starts and how it runs is here.

// startJob starts the side job name when it has work and no run holds its lock. err is what its look for work gave:
// a store that is busy is no failure, and the next start asks again.
func (r *Repo) startJob(name string, work bool, err error) error {
	if errors.Is(err, process.ErrNotKnown) {
		return nil
	}
	if err != nil || !work {
		return err
	}
	if err := os.MkdirAll(r.state(name), 0o755); err != nil {
		return err
	}
	unlock, free, err := r.tryLock(name + "/" + name + ".lock")
	if err != nil || !free {
		return err
	}
	unlock()
	return r.detach(name+"/run.log", name, r.Bare)
}

// runJob runs the side job name under its lock: round after round until one finds no work, each reading the green main
// again, so a main that went green meanwhile is published too. A failure ends the run; the next start tries again.
// Every lookup of the run waits for a busy store within one budget.
func (r *Repo) runJob(name string, round func(ctx context.Context) (more bool, err error)) error {
	unlock, err := r.lock(name + "/" + name + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	ctx := process.EnsureBudget(context.Background(), limit.Busy())
	for {
		if more, err := round(ctx); err != nil || !more {
			return err
		}
	}
}

// stateLines is the lines of a side job's state file, none when there is no file.
func (r *Repo) stateLines(name, file string) []string {
	data, _ := os.ReadFile(r.state(name, file))
	return strings.Fields(string(data))
}

// appendState adds line to a side job's state file.
func (r *Repo) appendState(name, file, line string) error {
	f, err := os.OpenFile(r.state(name, file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// origin is what a publish says of where it came from: the repo's page on GitHub, "" for a repo with no copy there, and
// the time of the commit.
func (r *Repo) origin(commit string) (source string, when time.Time, err error) {
	created, err := r.git("log", "-1", "--format=%cI", commit)
	if err != nil {
		return "", when, err
	}
	if when, err = time.Parse(time.RFC3339, created); err != nil {
		return "", when, err
	}
	if url, err := r.git("remote", "get-url", "github"); err == nil {
		source = ship.Source(url)
	}
	return source, when, nil
}
