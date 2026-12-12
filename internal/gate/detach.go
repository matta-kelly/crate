package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/process"
)

// What StartWorker did for the worker.
const (
	WorkerIdle    = "idle"    // no change waits
	WorkerStarted = "started" // it started one
	WorkerRunning = "running" // one runs already
	WorkerPaused  = "paused"  // the machine is paused: none starts until crate apply finds it well
)

// StartWorker starts the repo's worker, crate queue run <bare>, when changes wait, none runs and the machine is not
// paused, and says which it found. Its output goes to worker.log. It also starts the publish of the green main's apps
// not yet published (StartShip), the dev image cache's pending work (StartCache), the declared images not yet published
// (StartImages), the declared artifacts not yet published (StartArtifacts), the npm versions whose packed package is
// not on their GitHub release yet (StartNpm), and a postsubmit that crate could not run (startRetry), so none of them,
// when it cannot start, ever holds the queue.
func (r *Repo) StartWorker() (string, error) {
	var ship, cache error
	if err := r.StartShip(); err != nil {
		ship = fmt.Errorf("the publish did not start: %w", err)
	}
	if err := r.StartCache(); err != nil {
		cache = fmt.Errorf("the dev image cache did not start: %w", err)
	}
	var images error
	if err := r.StartImages(); err != nil {
		images = fmt.Errorf("the images' publish did not start: %w", err)
	}
	var artifacts error
	if err := r.StartArtifacts(); err != nil {
		artifacts = fmt.Errorf("the artifacts' publish did not start: %w", err)
	}
	var npm error
	if err := r.StartNpm(); err != nil {
		npm = fmt.Errorf("the npm release did not start: %w", err)
	}
	var retry error
	if err := r.startRetry(); err != nil {
		retry = fmt.Errorf("the postsubmit to run again did not start: %w", err)
	}
	state, err := r.startWorker()
	var worker error
	if err != nil {
		worker = fmt.Errorf("its worker did not start: %w", err)
	}
	var side error
	if joined := errors.Join(ship, cache, images, artifacts, npm, retry); joined != nil {
		side = &SideJobError{Err: joined}
	}
	return state, errors.Join(worker, side)
}

// SideJobError is what StartWorker found of the jobs beside the worker (the publish, the dev image cache, the images,
// the artifacts, the npm release, a postsubmit to run again) that did not start. The change is in the queue and the
// worker is not its failure: a pusher is told of it apart from a failed land, and each job's own record stays.
type SideJobError struct{ Err error }

func (e *SideJobError) Error() string { return e.Err.Error() }
func (e *SideJobError) Unwrap() error { return e.Err }

// SplitSideJobs separates the side jobs' error from the rest of an error StartWorker gave: the rest is nil when only
// a side job did not start.
func SplitSideJobs(err error) (side, rest error) {
	if err == nil {
		return nil, nil
	}
	var parts []error
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts = joined.Unwrap()
	} else {
		parts = []error{err}
	}
	var sides, others []error
	for _, part := range parts {
		if _, ok := part.(*SideJobError); ok {
			sides = append(sides, part)
		} else {
			others = append(others, part)
		}
	}
	return errors.Join(sides...), errors.Join(others...)
}

// startWorkerFor starts the worker for a pusher who waits. A side job that did not start is told to the pusher once,
// as that and not as a failed land, and the land goes on; only the worker's own failure is an error.
func (r *Repo) startWorkerFor(out io.Writer, told *string) (string, error) {
	state, err := r.StartWorker()
	side, rest := SplitSideJobs(err)
	if side != nil && side.Error() != *told {
		*told = side.Error()
		fmt.Fprintf(out, "crate: not a failed land, a job beside it did not start: %v\ncrate: your change is in the queue and the land goes on\n", side)
	}
	return state, rest
}

func (r *Repo) startWorker() (string, error) {
	q, err := r.readQueue()
	if err != nil {
		return "", err
	}
	if len(q) == 0 {
		return WorkerIdle, nil
	}
	h, err := machine.ReadHealth()
	if err != nil {
		return "", err
	}
	if h.Paused != "" {
		return WorkerPaused, nil
	}
	unlock, free, err := r.tryLock("worker.lock")
	if err != nil {
		return "", err
	}
	if !free {
		return WorkerRunning, nil
	}
	unlock()
	return WorkerStarted, r.detach("worker.log", "queue", r.Bare, "run")
}

// startPostsubmit starts crate postsubmit <bare>. Its output goes to postsubmit/run.log.
func (r *Repo) startPostsubmit() error {
	if err := os.MkdirAll(r.state("postsubmit"), 0o755); err != nil {
		return err
	}
	return r.detach("postsubmit/run.log", "postsubmit", r.Bare)
}

// detach starts crate with args with no tie to the hook or unit that starts it, so a push does not wait for it, and
// neither a closed connection nor the end of a oneshot unit stops it. Its output is appended to the state file log.
//
// On this machine it is a service of the user's manager, in crate's own slice (machine.Own), and the call that starts
// it waits until it runs: so a start that fails is this error, never a "started" that is not, and the worker is the
// manager's from its first instant. A scope could not be that: its systemd-run is the caller's child until the manager
// has made the scope, and a timer's crate apply that ended first took it down with the unit. Behind a remote engine it
// is a child in a session of its own.
func (r *Repo) detach(log string, args ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	path, err := filepath.Abs(r.state(log))
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(r.Bare)
	if err != nil {
		return err
	}
	// git hands its hooks more open files than stdin, stdout and stderr, and waits for the push until every copy of
	// them is closed: the child must not keep one.
	if fds, err := os.ReadDir("/proc/self/fd"); err == nil {
		for _, fd := range fds {
			if n, err := strconv.Atoi(fd.Name()); err == nil && n > 2 {
				syscall.CloseOnExec(n)
			}
		}
	}
	if own := machine.Own(); own != "" {
		prog, argv, env := own.Service(path, dir, self, args...)
		if _, err := process.Combined(context.Background(), process.Call{Name: "systemd-run", Prog: prog, Args: argv,
			Env: env, Limit: limit.Systemd()}); err != nil {
			return fmt.Errorf("crate %s did not start in crate's own slice %s: the user's manager (found at $XDG_RUNTIME_DIR/bus): %w",
				args[0], own, err)
		}
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(self, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
