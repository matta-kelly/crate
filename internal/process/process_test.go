package process_test

// The runner: a call's whole process group gets TERM at its limit or when its context ends, and KILL after the grace;
// Run returns only after that.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/process"
)

// gone says the process is no longer running: there is none, or it is a zombie its new parent has not reaped yet.
func gone(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no pid in %s", path)
	return 0
}

// A call past its limit: its group gets TERM, which a shell that traps it notes, then KILL after the grace, which
// takes the child that ignores TERM. Run returns after the grace, not before, and names the limit.
func TestACallPastItsLimitGetsTermThenKillOnItsWholeGroup(t *testing.T) {
	t.Setenv("CRATE_LIMIT_SCALE", "3600") // the grace is 1 s
	dir := t.TempDir()
	child, termed := filepath.Join(dir, "child"), filepath.Join(dir, "termed")
	script := `(trap "" TERM; exec sleep 60) & echo $! >` + child + `
trap 'echo term >` + termed + `' TERM
while :; do sleep 0.1; done`
	started := time.Now()
	err := process.Run(context.Background(), process.Call{Name: "the stubborn call", Prog: "sh", Args: []string{"-c", script},
		Limit: time.Second})
	took := time.Since(started)

	var failed *process.Error
	if !errors.As(err, &failed) || failed.Limit != time.Second {
		t.Fatalf("expected an error that names the limit, got %v", err)
	}
	if !strings.Contains(err.Error(), "the stubborn call did not finish within 1s") {
		t.Errorf("expected the error to name the call and its limit, got %q", err)
	}
	if _, err := os.Stat(termed); err != nil {
		t.Errorf("expected the shell to get TERM first, got no mark: %v", err)
	}
	if took < 1900*time.Millisecond || took > 6*time.Second {
		t.Errorf("expected Run to return after the limit and the grace (about 2 s), took %v", took)
	}
	pid := readPid(t, child)
	deadline := time.Now().Add(2 * time.Second)
	for !gone(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !gone(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("expected the child that ignores TERM to be killed with its group, pid %d still runs", pid)
	}
}

// A group that goes at TERM is not held for the grace.
func TestAGroupThatGoesAtTermIsNotHeldForTheGrace(t *testing.T) {
	t.Setenv("CRATE_LIMIT_SCALE", "")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	started := time.Now()
	err := process.Run(ctx, process.Call{Prog: "sh", Args: []string{"-c", "sleep 60 & wait"}})
	if took := time.Since(started); took > 3*time.Second {
		t.Errorf("expected Run to return soon after TERM, took %v (the grace is 10 s)", took)
	}
	var failed *process.Error
	if !errors.As(err, &failed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected a stopped call, got %v", err)
	}
}

// A call that exits non-zero gives its code, and Output keeps its stderr as the message.
func TestAFailedCallGivesItsCodeAndItsMessage(t *testing.T) {
	out, err := process.Output(context.Background(), process.Call{Prog: "sh", Args: []string{"-c", "echo out; echo why >&2; exit 3"}})
	if out != "out" {
		t.Errorf("expected stdout %q, got %q", "out", out)
	}
	if code := process.ExitCode(err); code != 3 {
		t.Errorf("expected exit code 3, got %d (%v)", code, err)
	}
	if err == nil || err.Error() != "sh -c: why" {
		t.Errorf("expected the error %q, got %v", "sh -c: why", err)
	}
	if code := process.ExitCode(nil); code != 0 {
		t.Errorf("expected 0 for no error, got %d", code)
	}
}

// A process that keeps the call's output open after the call exits never holds Run past the grace.
func TestAnOpenPipeDoesNotHoldACallPastTheGrace(t *testing.T) {
	t.Setenv("CRATE_LIMIT_SCALE", "3600")
	started := time.Now()
	_, _ = process.Output(context.Background(), process.Call{Prog: "sh", Args: []string{"-c", "sleep 60 & exit 0"},
		Limit: time.Second})
	if took := time.Since(started); took > 6*time.Second {
		t.Errorf("expected Run to return by the limit and the grace, took %v", took)
	}
}

// A lookup that passes its limit is not known yet: not a failure, and never a "no". A real failure keeps its code.
func TestALookupPastItsLimitIsNotKnownYetAndAFailureStaysOne(t *testing.T) {
	t.Setenv("CRATE_LIMIT_SCALE", "3600") // the grace is 1 s
	_, err := process.Lookup(context.Background(), process.Call{Prog: "sleep", Args: []string{"30"}, Limit: 200 * time.Millisecond})
	if !errors.Is(err, process.ErrNotKnown) {
		t.Errorf("expected not known yet, got %v", err)
	}
	_, err = process.Lookup(context.Background(), process.Call{Prog: "sh", Args: []string{"-c", "echo no store >&2; exit 1"}, Limit: 5 * time.Second})
	if errors.Is(err, process.ErrNotKnown) || process.ExitCode(err) != 1 || !strings.Contains(err.Error(), "no store") {
		t.Errorf("expected a failure of exit 1 that says what it said, got %v", err)
	}
}

// Await asks again each time the store is busy, and gives the answer of the ask that is served. A caller that cannot
// wait (Once) asks once. A caller whose time ends while the store is busy gets not known yet, with its own error.
func TestAwaitAsksAgainUntilTheStoreAnswers(t *testing.T) {
	t.Setenv("CRATE_LIMIT_SCALE", "3600")
	count := filepath.Join(t.TempDir(), "asks")
	// the store is busy for the first two asks, and answers the third
	script := `echo x >> ` + count + `; [ "$(wc -l < ` + count + `)" -ge 3 ] && { echo held; exit 0; }; exec sleep 30`
	call := process.Call{Prog: "sh", Args: []string{"-c", script}, Limit: 200 * time.Millisecond}
	out, err := process.Await(context.Background(), call)
	if err != nil || out != "held" {
		t.Fatalf("expected the answer of the third ask, got %q, %v", out, err)
	}

	once := filepath.Join(t.TempDir(), "asks")
	call.Args = []string{"-c", `echo x >> ` + once + `; exec sleep 30`}
	if _, err := process.Await(process.Once(context.Background()), call); !errors.Is(err, process.ErrNotKnown) {
		t.Errorf("expected not known yet from a caller that asks once, got %v", err)
	}
	if data, _ := os.ReadFile(once); strings.Count(string(data), "x") != 1 {
		t.Errorf("expected one ask, got %q", data)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	if _, err := process.Await(ctx, call); !errors.Is(err, process.ErrNotKnown) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("expected not known yet and the caller's time, got %v", err)
	}
}

// A caller has one budget of waiting for a busy store for all its asks (EnsureBudget). The first ask waits 2 of the 3
// seconds and is answered; the second finds the store busy for good and has only the 1 s that is left, not 3 s of its own.
func TestACallersAsksShareOneBudgetOfWaiting(t *testing.T) {
	t.Setenv("CRATE_LIMIT_SCALE", "3600")
	flag := filepath.Join(t.TempDir(), "busy")
	if err := os.WriteFile(flag, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := process.EnsureBudget(context.Background(), 3*time.Second)
	// busy while the flag is there: every ask waits for it, as podman waits for the lock
	call := process.Call{Prog: "sh", Args: []string{"-c", `while [ -e ` + flag + ` ]; do sleep 0.1; done; echo held`}, Limit: time.Second}
	go func() { time.Sleep(1500 * time.Millisecond); _ = os.Remove(flag) }()
	start := time.Now()
	if out, err := process.Await(ctx, call); err != nil || out != "held" {
		t.Fatalf("the first ask: expected the answer, got %q, %v", out, err)
	}
	spent := time.Since(start)
	if err := os.WriteFile(flag, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	second := time.Now()
	if _, err := process.Await(ctx, call); !errors.Is(err, process.ErrNotKnown) {
		t.Fatalf("the second ask: expected not known yet, got %v", err)
	}
	if got := time.Since(second); got > 2*time.Second+(3*time.Second-spent) {
		t.Errorf("the second ask: expected it to wait for what was left of the budget (3 s less %v), waited %v", spent, got)
	}
	if total := time.Since(start); total > 6*time.Second {
		t.Errorf("both asks: expected one budget of 3 s plus an ask, got %v", total)
	}
}
