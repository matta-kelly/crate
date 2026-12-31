// Package gate is crate's merge queue on a repo's main on the server, and what follows a move of main: the copy
// to GitHub and the release. Main moves only to a tree that passed its check, and only the
// queue moves it.
// A hook runs in the bare repo. The queue's state lives beside it, in <bare>/crate:
//
//	queue.json         the queue: its changes in order
//	queue.lock         one writer of queue.json at a time
//	queue/<sha>.log    each change's output, from every run it is in, ending in its verdict
//	worker.lock        held by the repo's one worker while it runs
//	worker.log         the worker's own output
//	runs/<n>/          run n's checkout: a worktree of the bare repo, kept warm
//	release.lock       one release or copy to GitHub at a time, so two moves of main go out in order
//	output/            each run's own output, <layer>-<run id>.log: a failed run's record names it (log_ref); kept OutputKeep
//	ship/              published (the last main whose image was published), run.log, ship.lock
//	log.jsonl          the record: one JSON line per step of each run: check, land, mirror, release
package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/logs"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/state"
)

// Repo is one bare repo on the server.
type Repo struct {
	Bare    string   // the bare repo, absolute
	bareEnv []string // the hook's env: in pre-receive, it reads the pushed objects from git's quarantine
}

// Open is the bare repo at bare. It takes the process's env as the bare repo's, then clears what points git at the
// bare repo, so every other program crate runs (a checkout's git, the dev image, podman) sees a plain env.
func Open(bare string) (*Repo, error) {
	abs, err := filepath.Abs(bare)
	if err != nil {
		return nil, err
	}
	// A bare repo holds HEAD at its top. Any other path is refused, so a wrong path never gets crate's state folders.
	if _, err := os.Stat(filepath.Join(abs, "HEAD")); err != nil {
		return nil, fmt.Errorf("%s is not a bare repo", bare)
	}
	r := &Repo{Bare: abs, bareEnv: os.Environ()}
	for _, key := range []string{"GIT_DIR", "GIT_QUARANTINE_PATH", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		os.Unsetenv(key)
	}
	return r, nil
}

// Name is the repo's name, from its folder: que-pasa.git gives que-pasa.
func (r *Repo) Name() string { return strings.TrimSuffix(filepath.Base(r.Bare), ".git") }

func (r *Repo) state(parts ...string) string {
	return filepath.Join(append([]string{r.Bare, "crate"}, parts...)...)
}

// git runs git in the bare repo, with the hook's env, within its limit: limit.GitRemote for a call that reaches
// GitHub, else limit.Git. Its stdout, trimmed.
func (r *Repo) git(args ...string) (string, error) {
	within := limit.Git()
	if args[0] == "push" || args[0] == "fetch" {
		within = limit.GitRemote()
	}
	return process.Output(context.Background(), process.Call{Name: "git " + args[0], Prog: "git",
		Args: append([]string{"-C", r.Bare}, args...), Env: r.bareEnv, Limit: within})
}

// gitIn is git with in as its stdin.
func (r *Repo) gitIn(in string, args ...string) error {
	_, err := process.Output(context.Background(), process.Call{Name: "git " + args[0], Prog: "git",
		Args: append([]string{"-C", r.Bare}, args...), Env: r.bareEnv, Limit: limit.Git(), Stdin: strings.NewReader(in)})
	return err
}

// main is main's commit, or "" when there is none.
func (r *Repo) main() string {
	out, err := r.git("rev-parse", "--verify", "-q", "refs/heads/main")
	if err != nil {
		return ""
	}
	return out
}

// hasGithub says the bare repo copies to the remote github.
func (r *Repo) hasGithub() bool {
	_, err := r.git("remote", "get-url", "github")
	return err == nil
}

// work runs git in a checkout of the bare repo, with the plain env, within limit.Git. Its combined output.
func work(dir string, args ...string) (string, error) {
	return process.Combined(context.Background(), process.Call{Name: "git " + args[0], Prog: "git",
		Args: append([]string{"-C", dir}, args...), Limit: limit.Git()})
}

// worktree makes dir a worktree of the bare repo, detached, when it is not one yet. A worktree shares the bare repo's
// objects and refs, so a commit made in it is the bare repo's at once.
func (r *Repo) worktree(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return nil
	}
	_ = os.RemoveAll(dir)
	_, _ = r.git("worktree", "prune")
	if _, err := r.git("worktree", "add", "-q", "--detach", dir); err != nil {
		return err
	}
	return nil
}

// dropWorktree removes the worktree at dir, and what git keeps of it.
func (r *Repo) dropWorktree(dir string) {
	_, _ = r.git("worktree", "remove", "--force", dir)
	_ = os.RemoveAll(dir)
	_, _ = r.git("worktree", "prune")
}

// begin starts a run of layer on commit, on the repo's record, <bare>/crate/log.jsonl. Its summary goes to out; a nil
// out prints none. The run has an output file of its own (outputDir), which its record names when it fails.
func (r *Repo) begin(layer, system, commit string, out io.Writer) *record.Run {
	rec := record.Start(r.state("log.jsonl"), out, record.Line{Layer: layer, Repo: r.Name(), System: system, Commit: commit})
	_ = logs.Ready(r.Name()) // the run's file is made when its folder is; a machine without the root has none (Ready says why)
	rec.Output(r.outputDir())
	return rec
}

// outputDir holds the output of each run, one file for each: <layer>-<run id>.log, and each change's log,
// land-<sha>.log. It is the repo's folder under the logs' root (/var/log/crate, internal/logs), never the bare repo's
// own folder in the account's home. A failed run's record names its file as its log_ref. Sweep takes a file out once it
// is OutputKeep old.
func (r *Repo) outputDir() string { return logs.Dir(r.Name()) }

// oldOutputDir is where the output was kept before the logs had a root of their own: <bare>/crate/output. Nothing is
// written there now; Sweep takes what is in it out as it ages, until it is empty.
func (r *Repo) oldOutputDir() string { return r.state("output") }

// OutputKeep is how long a run's output file is kept: as long as Loki keeps the record that names it.
const OutputKeep = 30 * 24 * time.Hour

// Sweep removes the run output older than OutputKeep, and says how many files it removed. crate apply runs it, for
// each repo, so the state does not grow for ever.
func (r *Repo) Sweep(now time.Time) (int, error) {
	removed := 0
	var first error
	for _, dir := range []string{r.outputDir(), r.oldOutputDir()} {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil || e.IsDir() || now.Sub(info.ModTime()) < OutputKeep {
				continue
			}
			if os.Remove(filepath.Join(dir, e.Name())) == nil {
				removed++
			}
		}
	}
	return removed, first
}

// FixLogs makes the repo's folder of logs and takes it and its logs to the logs' modes (internal/logs). crate apply
// runs it, so a log made with another mode is mended with no hand. A machine without the logs' root is the error that
// says dazoo has not declared it.
func (r *Repo) FixLogs() error {
	if err := logs.Ready(r.Name()); err != nil {
		return err
	}
	return logs.Fix(r.outputDir(), ".log")
}

// lock takes the lock file name, waiting for it. The lock is freed when the process ends, or by the func it gives.
func (r *Repo) lock(name string) (func(), error) { return state.Lock(r.state(name), true) }

// tryLock takes the lock file name when it is free, and says whether it took it. A lock it cannot open or take for
// any reason but another holder is an error, never "held".
func (r *Repo) tryLock(name string) (func(), bool, error) {
	unlock, err := state.Lock(r.state(name), false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("the lock %s: %w", r.state(name), err)
	}
	return unlock, true, nil
}

// Zero says sha is git's all-zeros id: no commit, a new ref or a deletion.
func Zero(sha string) bool { return regexp.MustCompile(`^0+$`).MatchString(sha) }

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// VersionTag says the tag is shaped like a version: v or <folder>-v, then a digit. Only the release makes those.
func VersionTag(tag string) bool {
	return regexp.MustCompile(`^v[0-9]`).MatchString(tag) || regexp.MustCompile(`-v[0-9]`).MatchString(tag)
}

// FirstVersionCommand is the command, run on the server, that sets a package's first version in the bare repo.
func (r *Repo) FirstVersionCommand(tag string) string {
	return fmt.Sprintf("git -C %s tag %s <commit>", r.Bare, tag)
}

// CopyMain pushes commit to github's main, when the bare repo has the remote, logs the copy, and says so (the event
// mirrored-<repo>). It holds the release lock, so it and crate apply's (CatchUp) are one after the other.
func (r *Repo) CopyMain(commit string) error {
	if !r.hasGithub() {
		return nil
	}
	unlock, err := r.lock("release.lock")
	if err != nil {
		return err
	}
	defer unlock()
	return r.copyMain(commit)
}

// copyMain is CopyMain for a holder of the release lock.
func (r *Repo) copyMain(commit string) error {
	rec := r.begin(record.LayerMirror, "", commit, nil)
	if _, err := r.git("push", "-q", "github", commit+":refs/heads/main"); err != nil {
		rec.End(record.VerdictOf(err), record.Detail{FailedCheck: "push", Reason: err.Error()})
		return err
	}
	rec.End(record.Pass, record.Detail{})
	r.event(eventMirrored+r.Name(), commit)
	return nil
}
