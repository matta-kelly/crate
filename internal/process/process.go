// Package process is the one way crate runs another program. A call runs in a process group of its own, so what it
// starts goes with it. At its limit, or when its context ends, the whole group gets TERM, and KILL after limit.Grace,
// and Run returns only after that: a stopped call never leaves a process behind, and never holds its caller.
package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
)

// Call is one run of a program.
type Call struct {
	Name   string        // what its error calls it; "" for the program and its first argument
	Prog   string        // the program, found on PATH
	Args   []string      // its arguments
	Env    []string      // its env; nil for the caller's own
	Dir    string        // its folder; "" for the caller's
	Limit  time.Duration // the longest it may run; 0 for no limit of its own, so the context alone ends it
	Stdin  io.Reader     // nil for none
	Stdout io.Writer     // nil drops it
	Stderr io.Writer     // nil drops it
	// Foreground is the caller's own command, as crate run's: it stays in the caller's process group, so a signal
	// from the terminal reaches it, and only it gets TERM.
	Foreground bool
}

// Error is a call that did not pass: it exited non-zero, ran past its limit, was stopped when its context ended, or
// did not start.
type Error struct {
	Name    string
	Code    int           // its exit code; -1 when it did not exit by itself
	Message string        // its own message, from its stderr when Output kept it
	Limit   time.Duration // its limit, when it ran past it
	Stopped error         // the context's error, when the context ended first
	err     error
}

func (e *Error) Error() string {
	switch {
	case e.Stopped != nil:
		return fmt.Sprintf("%s was stopped: %v", e.Name, e.Stopped)
	case e.Limit > 0:
		return fmt.Sprintf("%s did not finish within %v", e.Name, e.Limit)
	case e.Message != "":
		return fmt.Sprintf("%s: %s", e.Name, e.Message)
	}
	return fmt.Sprintf("%s: %v", e.Name, e.err)
}

// Unwrap is the context's error for a stopped call, else the program's own.
func (e *Error) Unwrap() error {
	if e.Stopped != nil {
		return e.Stopped
	}
	return e.err
}

// ExitCode is the exit code of a call that exited by itself: 0 for nil, -1 for one that did not exit by itself.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var failed *Error
	if errors.As(err, &failed) {
		return failed.Code
	}
	return -1
}

// Run runs the call, its output to its writers.
func Run(ctx context.Context, c Call) error {
	name := c.Name
	if name == "" {
		name = c.Prog
		if len(c.Args) > 0 {
			name += " " + c.Args[0]
		}
	}
	callCtx := ctx
	if c.Limit > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, c.Limit)
		defer cancel()
	}
	cmd := exec.CommandContext(callCtx, c.Prog, c.Args...)
	cmd.Env, cmd.Dir = c.Env, c.Dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = c.Stdin, c.Stdout, c.Stderr
	if !c.Foreground {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	var stopped time.Time
	cmd.Cancel = func() error {
		stopped = time.Now()
		if c.Foreground {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		} else {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
		return nil
	}
	// Past the grace, Wait kills the program itself and closes its pipes, so a process that keeps them never holds it.
	cmd.WaitDelay = limit.Grace()
	err := cmd.Run()
	if !stopped.IsZero() && !c.Foreground {
		sweep(cmd.Process.Pid, stopped.Add(limit.Grace()))
	}
	if err == nil {
		return nil
	}
	failed := &Error{Name: name, Code: -1, err: err}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		failed.Stopped = ctx.Err()
	case callCtx.Err() != nil:
		failed.Limit = c.Limit
	case errors.As(err, &exit) && exit.Exited():
		failed.Code = exit.ExitCode()
	}
	return failed
}

// Output runs the call and gives its stdout, trimmed. Its stderr goes to c.Stderr too, and is the error's message, so a
// failure says what the program said.
func Output(ctx context.Context, c Call) (string, error) {
	var out, errb bytes.Buffer
	stdout := io.Writer(&out)
	if c.Stdout != nil {
		stdout = io.MultiWriter(&out, c.Stdout)
	}
	stderr := io.Writer(&errb)
	if c.Stderr != nil {
		stderr = io.MultiWriter(&errb, c.Stderr)
	}
	c.Stdout, c.Stderr = stdout, stderr
	err := Run(ctx, c)
	var failed *Error
	if errors.As(err, &failed) {
		failed.Message = strings.TrimSpace(errb.String())
	}
	return strings.TrimSpace(out.String()), err
}

// Combined runs the call and gives its stdout and stderr as one text, trimmed, which is also the error's message.
func Combined(ctx context.Context, c Call) (string, error) {
	var out bytes.Buffer
	both := io.Writer(&out)
	if c.Stdout != nil {
		both = io.MultiWriter(&out, c.Stdout)
	}
	c.Stdout, c.Stderr = both, both
	err := Run(ctx, c)
	text := strings.TrimSpace(out.String())
	var failed *Error
	if errors.As(err, &failed) {
		failed.Message = text
	}
	return text, err
}

// sweep waits until the group is empty or the deadline passes, then kills what is left of it.
func sweep(group int, deadline time.Time) {
	for time.Now().Before(deadline) {
		if syscall.Kill(-group, 0) != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(-group, syscall.SIGKILL)
}

// ErrNotKnown is the answer of a lookup that passed its time: not yes, not no, and not a failure. The store was busy
// (a build's commit, an image's removal or a prune holds the store's lock), so the ask did not get its turn.
var ErrNotKnown = errors.New("not known yet")

// Lookup runs a call that only reads the engine's store, or moves a name in it (podman image exists, tag, image rm),
// as Output does, within c.Limit. A call that passes its limit is stopped and gives ErrNotKnown: a busy store is not
// a failure, and the caller decides whether to ask again (Await) or to leave the work for its next start. Any other
// failure, an exit code, a program that does not start, a stopped context, is returned as Output returns it.
func Lookup(ctx context.Context, c Call) (string, error) {
	out, err := Output(ctx, c)
	var failed *Error
	if errors.As(err, &failed) && failed.Stopped == nil && failed.Limit > 0 {
		return "", fmt.Errorf("%s did not get its turn at the store in %v: %w", failed.Name, failed.Limit, ErrNotKnown)
	}
	return out, err
}

type onceKey struct{}

// Once marks ctx for a caller that cannot wait: an Await under it asks once, and gives ErrNotKnown when the store is
// busy. That caller leaves the work for its next start.
func Once(ctx context.Context) context.Context { return context.WithValue(ctx, onceKey{}, true) }

type budgetKey struct{}

// Budget is the time a caller has to wait for a busy store, all its asks together.
type Budget struct {
	mu     sync.Mutex
	left   time.Duration
	waited time.Duration // all the time asks waited unanswered, whatever the total
}

// Spent is all the time the asks under this budget waited for a store that did not answer. A caller that has a limit of its
// own takes it from its time: what the store took was not the caller's.
func (b *Budget) Spent() time.Duration {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waited
}

// BudgetOf is the budget ctx carries, or nil. A part of a run that has its own context (a down that must go on when the
// run is stopped) takes the run's budget from it, and puts it on its own with WithBudget.
func BudgetOf(ctx context.Context) *Budget {
	b, _ := ctx.Value(budgetKey{}).(*Budget)
	return b
}

// WithBudget is ctx with the budget b, the one of another context.
func WithBudget(ctx context.Context, b *Budget) context.Context {
	return context.WithValue(ctx, budgetKey{}, b)
}

func (b *Budget) spend(d time.Duration) (left time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left -= d
	b.waited += d
	return b.left
}

// EnsureBudget gives ctx the one budget of waiting for a busy store that a caller has, total, for every Await under
// it, unless ctx has one already. A caller that asks the store more than once (a check's image, an up, a run of the
// ship) takes one at its start, so many asks never wait longer than one. Only the time of asks that were not
// answered is spent: a build, a pull or a check that runs between them costs the budget nothing.
func EnsureBudget(ctx context.Context, total time.Duration) context.Context {
	if ctx.Value(budgetKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, budgetKey{}, &Budget{left: total})
}

// Await is Lookup that asks again each time the answer is not known yet, until it is, until the caller's budget of
// waiting (EnsureBudget; limit.Busy for a caller that took none) is spent, or until ctx ends. A budget spent, or a ctx that
// ends while the answer is still not known, gives ErrNotKnown (and the context's error), with the ask it waited for.
// Every ask is a call of its own, so a busy store never holds a caller longer than its budget and its context say.
// Under Once it asks once.
func Await(ctx context.Context, c Call) (string, error) {
	b := BudgetOf(ctx)
	if b == nil {
		b = &Budget{left: limit.Busy()}
	}
	for {
		start := time.Now()
		out, err := Lookup(ctx, c)
		var failed *Error
		switch {
		case errors.Is(err, ErrNotKnown):
			if left := b.spend(time.Since(start)); ctx.Value(onceKey{}) != nil || ctx.Err() != nil || left <= 0 {
				return "", err
			}
		case errors.As(err, &failed) && failed.Stopped != nil && errors.Is(failed.Stopped, context.DeadlineExceeded):
			// the caller's time passed with the ask under way: the store had not answered, and the time it had waited is spent
			b.spend(time.Since(start))
			return "", fmt.Errorf("%s did not get its turn at the store, asked every %v, before its caller's time was out: %w (%w)",
				failed.Name, c.Limit, ErrNotKnown, failed.Stopped)
		default:
			return out, err
		}
	}
}
