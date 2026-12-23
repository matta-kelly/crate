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
	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("land", landVerb) }

const landUsage = "crate [-C <path>] land [--no-wait]"

// landVerb puts HEAD on main through the repo's merge queue, on its remote server: HEAD enters the queue as
// refs/queue/<sha>, and the push waits for crate's verdict, printing the check's output as it comes. The land is done
// when the server keeps refs/landed/<sha>, at the main commit it landed as. A linked worktree that landed is done, so it
// goes with its workspace and its branch, unless it holds what did not land. Else HEAD's branch moves to main. The repo's
// main checkout fast-forwards. --no-wait returns once HEAD is queued. Not landed exits 1, crate's verdict line above it.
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
		return err
	}
	main, _ := gitOut("rev-parse", "--short", "server/main")
	fmt.Printf("crate land: %s landed; main is %s on the server, and GitHub gets it once it is green\n", sha[:7], main)
	dir, first := mustOut("rev-parse", "--show-toplevel"), mainCheckout()
	branch, _ := gitOut("symbolic-ref", "-q", "--short", "HEAD")
	if err := endLanded(sha); err == nil {
		fmt.Printf("crate land: %s removed, with its workspace and branch %s; the repo is %s\n", dir, branch, first)
	} else {
		if !errors.Is(err, change.MainClone) {
			fmt.Fprintf(os.Stderr, "crate land: %s kept: %v\n", dir, err)
		}
		moveToMain(sha)
	}
	fastForwardMain(first)
	return nil
}

// endLanded ends this checkout, its folder and what it runs, when sha is all it holds. Else the error says why it is kept.
func endLanded(sha string) error {
	w, err := openWorkspace()
	if err != nil {
		return err
	}
	return w.system(system.Spec{Kind: system.Work, Out: os.Stderr}).Land(context.Background(), sha)
}

// moveToMain moves HEAD's branch from sha to where it landed. One that has moved on since has a commit that did not land.
func moveToMain(sha string) {
	if mustOut("rev-parse", "HEAD") != sha {
		fmt.Fprintf(os.Stderr, "crate land: HEAD not moved to server/main: it is no longer at %s\n", sha[:7])
	} else if err := gitRun(io.Discard, "reset", "-q", "--keep", "server/main"); err != nil {
		fmt.Fprintln(os.Stderr, "crate land: HEAD not moved to server/main: uncommitted changes in the same files")
	}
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

// mustOut is gitOut's stdout, empty on an error.
func mustOut(args ...string) string {
	out, _ := gitOut(args...)
	return out
}

// queued says the server's queue holds the ref.
func queued(ref string) bool {
	return gitRun(io.Discard, "ls-remote", "--exit-code", "server", ref) == nil
}

// fastForwardMain moves the repo's main checkout, its first worktree, to server/main when it has main checked out and
// the move is a clean fast-forward. One with its own commits, or an uncommitted change in the same files, stays.
func fastForwardMain(dir string) {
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
