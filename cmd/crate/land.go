package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("land", landVerb) }

const landUsage = "crate [-C <path>] land [--no-wait]"

// landVerb puts HEAD on main through the repo's merge queue, on its remote server: HEAD enters the queue as
// refs/queue/<sha>, and the push waits for crate's verdict, printing the check's output as it comes. The land is done
// when the server keeps refs/landed/<sha>, at the main commit it landed as; HEAD's branch then moves to main, and the
// repo's main checkout fast-forwards. A linked worktree that landed is done, so it goes: its workspace, the worktree
// and its branch. --no-wait returns once HEAD is queued. Not landed exits 1, crate's verdict line above it.
func landVerb(args []string) error {
	flags := flag.NewFlagSet("land", flag.ContinueOnError)
	noWait := flags.Bool("no-wait", false, "")
	if err := parseFlags(flags, landUsage, args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return usagef("%s", landUsage)
	}
	if _, err := gitOut("remote", "get-url", "server"); err != nil {
		return errors.New("this checkout has no remote named server: a repo on crate lands through its server's merge queue")
	}
	if err := gitRun(io.Discard, "fetch", "-q", "server", "main"); err != nil {
		return err
	}
	sha, err := gitOut("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if ahead, _ := gitOut("rev-list", "server/main..HEAD"); ahead == "" {
		return errors.New("HEAD has nothing that server/main lacks")
	}
	ref := "refs/queue/" + sha
	var said strings.Builder // what the server printed: its verdict line says whose fault a change that did not land is
	switch {
	case queued(ref):
		fmt.Printf("crate land: %s is in the queue already\n", sha[:7])
		if *noWait {
			return nil
		}
		fmt.Println("crate land: waiting for its verdict")
		for queued(ref) {
			time.Sleep(10 * time.Second)
		}
	case *noWait:
		if err := gitRun(os.Stderr, "push", "-q", "--no-verify", "-o", "crate.wait=no", "server", "HEAD:"+ref); err != nil {
			return fmt.Errorf("the server refused %s; its reason is above", sha[:7])
		}
		fmt.Printf("crate land: %s is queued; it lands when its check passes\n", sha[:7])
		return nil
	default:
		if err := gitRun(io.MultiWriter(os.Stderr, &said), "push", "--no-verify", "server", "HEAD:"+ref); err != nil {
			return fmt.Errorf("the server refused %s; its reason is above", sha[:7])
		}
	}
	// The verdict is the server's: refs/landed/<sha>, at the main commit the change landed as.
	if gitRun(io.Discard, "ls-remote", "--exit-code", "server", "refs/landed/"+sha) != nil {
		fmt.Fprintln(os.Stderr, notLandedText(sha, said.String()))
		return commandExit(1)
	}
	if err := gitRun(io.Discard, "fetch", "-q", "server", "main"); err != nil {
		fmt.Fprintf(os.Stderr, "crate land: server/main is not fetched: %v\n", err)
	}
	main, _ := gitOut("rev-parse", "--short", "server/main")
	fmt.Printf("crate land: %s landed; main is %s on the server, and GitHub gets it once it is green\n", sha[:7], main)
	fastForwardMain()
	return endLanded(sha)
}

// notLandedText is what crate land says when the server kept no refs/landed/<sha>, by the server's output said: its
// verdict line is "not landed: error: ..." when crate could not check the change (its machine failed, the change is
// not at fault), and any other when the change is wrong.
func notLandedText(sha, said string) string {
	if strings.Contains(said, "crate: not landed: error: ") {
		return fmt.Sprintf("crate land: %s was not checked: crate could not check it, and the change is not at fault (crate's verdict is above). Land it again", sha[:7])
	}
	return fmt.Sprintf("crate land: %s did not land; crate's verdict is above. Fix it, commit, and land again", sha[:7])
}

// endLanded ends a linked worktree whose commit sent has landed: its workspace, its folder and its branch go. One that
// holds anything more, a later commit or an unsaved file, keeps its folder and its data: it is stopped, and the reason is
// said. The repo's main checkout stays, moved to main when it is still at sent.
func endLanded(sent string) error {
	w, err := openWorkspace()
	if err != nil {
		return err
	}
	first := mainCheckout()
	if first == "" || first == w.root {
		if w.head() == sent {
			if err := gitRun(io.Discard, "reset", "-q", "--keep", "server/main"); err != nil {
				fmt.Fprintln(os.Stderr, "crate land: HEAD not moved to server/main: uncommitted changes in the same files")
			}
		}
		return nil
	}
	if err := w.home.Make(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit.Up())
	defer cancel()
	held, err := change.Hold(ctx, w.home.ID)
	if err != nil {
		return err
	}
	defer held.Release()
	if err := held.Alone(ctx); err != nil {
		return err
	}
	things, err := system.Inventory(ctx)
	if err != nil {
		return err
	}
	// stopped first, so nothing of its own writes to the folder while it is read
	if err := system.Stop(ctx, held, things); err != nil {
		return err
	}
	proof, err := change.Landed(w.home.ID, sent, true, w.head(), w.home.Left())
	if err != nil {
		fmt.Fprintf(os.Stderr, "crate land: %s is kept with its data, and stopped: %v\n", w.root, err)
		return nil
	}
	branch, _ := gitOut("symbolic-ref", "-q", "HEAD")
	if err := end(ctx, held, proof, nil); err != nil {
		return err
	}
	if err := gitRun(os.Stderr, "-C", first, "worktree", "remove", w.root); err != nil {
		return fmt.Errorf("%s landed and is kept: git did not remove it", w.root)
	}
	if branch != "" {
		// only while it is at the commit that landed
		_ = gitRun(io.Discard, "-C", first, "update-ref", "-d", branch, sent)
	}
	fmt.Printf("crate land: %s removed, with its workspace and its branch; the repo is %s\n", w.root, first)
	return nil
}

// mainCheckout is the repo's main checkout: its first worktree.
func mainCheckout() string {
	list, err := gitOut("worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(list, "\n")
	dir, _ := strings.CutPrefix(first, "worktree ")
	return dir
}

// queued says the server's queue holds the ref.
func queued(ref string) bool {
	return gitRun(io.Discard, "ls-remote", "--exit-code", "server", ref) == nil
}

// fastForwardMain moves the repo's main checkout, its first worktree, to server/main when it has main checked out and
// the move is a clean fast-forward. One with its own commits, or an uncommitted change in the same files, stays.
func fastForwardMain() {
	dir := mainCheckout()
	if dir == "" {
		return
	}
	if head, _ := gitOut("-C", dir, "symbolic-ref", "-q", "HEAD"); head != "refs/heads/main" {
		return
	}
	if err := gitRun(io.Discard, "-C", dir, "merge", "-q", "--ff-only", "server/main"); err != nil {
		fmt.Fprintf(os.Stderr, "crate land: %s not moved: it has its own commits, or uncommitted changes in the same files\n", dir)
		return
	}
	at, _ := gitOut("-C", dir, "rev-parse", "--short", "HEAD")
	fmt.Printf("crate land: %s is at %s\n", dir, at)
}

// gitOut runs git and gives its stdout, trimmed.
func gitOut(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(out)), err
}

// gitRun runs git with its stdout and stderr to out.
func gitRun(out io.Writer, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}
