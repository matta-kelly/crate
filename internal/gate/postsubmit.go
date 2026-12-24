package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/logs"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/secrets"
	"github.com/matta-kelly/crate/internal/system"
)

// Postsubmit: the slow sets, too slow to hold a land, run on each new main after it moves. crate.toml's postsubmit
// names them, as arguments to scripts/check.sh, and postsubmit_timeout their limit (3600 seconds when it names
// none). A repo with postsubmit is published (copied to GitHub, then released) only once main passes it, so no version
// and no deploy is made from a main it failed (after.go). A red one is undone by a revert that jumps the queue, so it
// is checked like any change before main takes it.

// PostsubmitOf is the sets the commit's crate.toml names for postsubmit; "" for none.
func (r *Repo) PostsubmitOf(commit string) string { return r.declarationAt(commit).Postsubmit }

// Postsubmit runs the slow sets on main as it stands, one run at a time, so a run that waited tests every land since
// the last. Green: main is the new green, and is published. Red: a revert of the commits since the last green enters
// the queue first, and GitHub keeps the last green main.
func (r *Repo) Postsubmit(out io.Writer) error {
	dir := r.state("post")
	if err := os.MkdirAll(r.state("postsubmit"), 0o755); err != nil {
		return err
	}
	if err := r.worktree(dir); err != nil {
		return err
	}
	unlock, err := r.lock("postsubmit.lock")
	if err != nil {
		return err
	}
	defer unlock()
	main := r.main()
	if main == "" {
		return nil
	}
	data, _ := os.ReadFile(r.state("postsubmit", "green"))
	green := strings.TrimSpace(string(data))
	if main == green {
		return nil
	}
	// The tree a green main had passes again: a revert back to it, or a change of nothing.
	if green != "" {
		a, _ := r.git("rev-parse", main+"^{tree}")
		b, _ := r.git("rev-parse", green+"^{tree}")
		if a == b {
			r.begin(record.LayerPostsubmit, r.postsubmitSystem(), main, nil).End(record.Pass, record.Detail{})
			r.green(main, out)
			return nil
		}
	}
	_, _ = work(dir, "checkout", "-q", "-f", "--detach", main)
	_, _ = work(dir, "clean", "-q", "-fdx", "-e", "node_modules")
	decl, err := declaration.Load(dir)
	if err != nil {
		return err
	}
	rec := r.begin(record.LayerPostsubmit, r.postsubmitSystem(), main, nil)
	if err := logs.Ready(r.Name()); err != nil { // as a check's: no place for the output is an error of the machine
		rec.End(record.Error, record.Detail{FailedCheck: "logs", Reason: err.Error()})
		return err
	}
	// the run's own output, a file of this run alone (a rerun of the same main is a new run, a new file)
	logFile := rec.Output(r.outputDir())
	path := rec.OutputPath()
	// the apps the mains since the last green changed, as a check's are; every app when no main is green yet
	apps, err := changedApps(dir, green, decl)
	if err == nil {
		err = r.run(context.Background(), trial{kind: system.Postsubmit, name: r.postsubmitSystem(), dir: dir, decl: decl, apps: apps,
			limit: seconds(decl.PostsubmitTimeout, 3600), args: strings.Fields(decl.Postsubmit), rec: rec, out: logFile})
	}
	if err == nil {
		rec.End(record.Pass, record.Detail{})
		if err := machine.Passed(); err != nil {
			fmt.Fprintf(out, "crate: the machine's health: %v\n", err)
		}
		r.green(main, out)
		return nil
	}
	reason := why(rec, err)
	if !fault.IsChange(err) {
		// crate could not run it: no revert, and main is not green. It runs again (startRetry).
		rec.End(record.Error, record.Detail{Reason: reason})
		if _, herr := machine.Erred(firstLine(err)); herr != nil {
			fmt.Fprintf(out, "crate: the machine's health: %v\n", herr)
		}
		r.retryLater(main, out)
		return err
	}
	if green == "" {
		rec.End(record.Fail, record.Detail{Reason: recovery(reason, "not reverted: no green main to go back to; fix main by hand")})
		return ErrRefused
	}
	step := rec.Step(record.Revert)
	revert, err := r.revert(green, main, path)
	if err != nil {
		step.End(err)
		rec.End(record.Fail, record.Detail{Reason: recovery(reason, "not reverted: "+err.Error()+"; fix main by hand")})
		return ErrRefused
	}
	step.End(nil)
	rec.End(record.Fail, record.Detail{Reason: recovery(reason, "reverted through the queue by "+short(revert)+"; fix the change and land it again")})
	return ErrRefused
}

// recovery is a failure's cause, then what became of it and what to do: the reason of a run that has both, at most
// record.ReasonMax characters, the cause cut short first.
func recovery(cause, next string) string {
	room := record.ReasonMax - len([]rune(next)) - 3
	if room < 20 {
		return record.Clip(next)
	}
	runes := []rune(cause)
	if len(runes) > room {
		cause = "..." + string(runes[len(runes)-room+3:])
	}
	return cause + " | " + next
}

// green keeps commit as the last green main, then publishes it.
func (r *Repo) green(commit string, out io.Writer) {
	_ = os.WriteFile(r.state("postsubmit", "green"), []byte(commit+"\n"), 0o644)
	_ = os.Remove(r.state("postsubmit", "retry"))
	r.publish(commit, out)
}

// retryLater keeps main as the postsubmit to run again, and how many times crate could not run it. At
// machine.PauseAfter it gives up: the next main that lands runs postsubmit again.
func (r *Repo) retryLater(main string, out io.Writer) {
	sha, count := r.retry()
	if sha != main {
		count = 0
	}
	count++
	if count >= machine.PauseAfter {
		_ = os.Remove(r.state("postsubmit", "retry"))
		fmt.Fprintf(out, "crate: crate could not run postsubmit on %s %d times; the next main that lands runs it\n", short(main), count)
		return
	}
	_ = os.WriteFile(r.state("postsubmit", "retry"), []byte(fmt.Sprintf("%s %d\n", main, count)), 0o644)
}

// retry is the postsubmit to run again and its count of errors; "" for none.
func (r *Repo) retry() (string, int) {
	data, err := os.ReadFile(r.state("postsubmit", "retry"))
	if err != nil {
		return "", 0
	}
	sha, n, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
	count, _ := strconv.Atoi(n)
	return sha, count
}

// startRetry starts the postsubmit that crate could not run, when it is still main, the machine is not paused and no
// postsubmit runs. A main that moved on starts its own.
func (r *Repo) startRetry() error {
	sha, _ := r.retry()
	if sha == "" {
		return nil
	}
	if sha != r.main() {
		return os.Remove(r.state("postsubmit", "retry"))
	}
	if paused() {
		return nil
	}
	unlock, free, err := r.tryLock("postsubmit.lock")
	if err != nil || !free {
		return err
	}
	unlock()
	return r.startPostsubmit()
}

// revert makes one commit on main as it stands that undoes green..red, with the failure's last lines in its message
// and red's author as its author, and puts it first in the queue, to be checked alone. It gives the commit.
func (r *Repo) revert(green, red, path string) (string, error) {
	dir := r.state("post")
	author, _ := r.git("log", "-1", "--format=%an <%ae>", red)
	count, _ := r.git("rev-list", "--count", green+".."+red)
	commits, _ := r.git("log", "--format=- %h %s", green+".."+red)
	message := fmt.Sprintf("revert: %s commits, red in postsubmit\n\nReverts %s..%s, which failed postsubmit:\n%s\n\nThe failure, its last lines (%s):\n%s",
		count, short(green), short(red), commits, path, tail(path, 30))
	host, _ := os.Hostname()
	ident := []string{"-c", "user.name=crate", "-c", "user.email=crate@" + host}
	_, _ = work(dir, "checkout", "-q", "-f", "--detach", r.main())
	if _, err := work(dir, append(ident, "revert", "--no-commit", green+".."+red)...); err != nil {
		_, _ = work(dir, "revert", "--abort")
		return "", errors.New("the revert does not apply; it needs a hand")
	}
	if o, err := work(dir, append(ident, "commit", "-q", "--author="+author, "-m", message)...); err != nil {
		_, _ = work(dir, "revert", "--abort")
		return "", fmt.Errorf("the revert's commit: %s", o)
	}
	sha, err := work(dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if _, err := r.git("update-ref", queueRef(sha), sha); err != nil {
		return "", err
	}
	if _, err := r.Enter(sha, true); err != nil {
		return "", err
	}
	_, side, err := r.StartWorker()
	return sha, errors.Join(err, side)
}

func tail(path string, n int) string {
	data, _ := os.ReadFile(path)
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return strings.Join(all, "\n")
}

func appendTo(path, text string) {
	if text == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, secrets.MaskString(text))
}
