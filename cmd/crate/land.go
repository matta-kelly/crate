package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("land", landVerb) }

const landUsage = "crate [-C <path>] land [--no-wait]"

// landVerb puts HEAD on main through the repo's merge queue, on its remote server: HEAD enters the queue as
// refs/queue/<sha>, and the push waits for crate's verdict, printing the check's output as it comes. The land is done
// when the server says that this one landed (answer), or that one before did whose end crate did not see. A linked worktree
// that landed is done, so it goes with its workspace and its branch, unless it holds what did not land. Else HEAD's branch
// moves to main. The repo's main checkout fast-forwards. --no-wait returns once HEAD is queued. Not landed exits 1, crate's
// verdict line above it.
func landVerb(args []string) error {
	flags := flag.NewFlagSet("land", flag.ContinueOnError)
	noWait := flags.Bool("no-wait", false, "")
	if err := parseFlags(flags, landUsage, args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return usagef("%s", landUsage)
	}
	dir, err := gitOut("rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if _, err := change.Linked(dir); err != nil && !errors.Is(err, change.MainClone) {
		return err
	}
	if _, err := gitOut("remote", "get-url", "server"); err != nil {
		return errors.New("this checkout has no remote named server: a repo on crate lands through its server's merge queue")
	}
	repo, err1 := gitOut("rev-parse", "--path-format=absolute", "--git-common-dir") // for all that is asked once the folder may be gone
	sha, err2 := gitOut("rev-parse", "HEAD")
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	branch, first := mustOut("symbolic-ref", "-q", "--short", "HEAD"), mainCheckout()
	before, inQueue, err := verdict(repo, sha)
	if err != nil {
		return err
	}
	if err := gitRun(io.Discard, "fetch", "-q", "server", "main"); err != nil {
		return err
	}
	ahead := mustOut("rev-list", "server/main..HEAD") != ""
	as := before
	switch {
	case before != "" && (ahead && onMain(repo, sha) || !ahead && madeHere(sha)):
		fmt.Printf("crate land: %s landed before\n", sha[:7])
	case !ahead:
		return errors.New("HEAD has nothing that server/main lacks")
	default:
		if before != "" {
			fmt.Printf("crate land: %s landed before, as %.7s, and main does not hold it now: it goes in again\n", sha[:7], before)
		}
		ref := "refs/queue/" + sha
		if err := (change.Sent{Folder: dir, Sha: sha, Repo: serverRepo(dir)}).Keep(); err != nil {
			return err
		}
		if *noWait && !inQueue {
			if err := gitRun(os.Stderr, "push", "-q", "--no-verify", "-o", "crate.wait=no", "server", "HEAD:"+ref); err != nil {
				change.Told(dir)
				return fmt.Errorf("the server refused %s; its reason is above", sha[:7])
			}
			fmt.Printf("crate land: %s is queued; it lands when its check passes. crate status says where it is\n", sha[:7])
			return nil
		}
		var said strings.Builder // what the server printed: its verdict line says whose fault a change that did not land is
		var pushed error
		if inQueue {
			fmt.Printf("crate land: %s is in the queue already\n", sha[:7])
			if *noWait {
				return nil
			}
		} else {
			pushed = gitRun(io.MultiWriter(os.Stderr, &said), "push", "--no-verify", "server", "HEAD:"+ref)
		}
		rejected := strings.Contains(said.String(), "[remote rejected]") || strings.Contains(said.String(), "crate: not landed")
		if as, err = answer(repo, sha, before, rejected); err != nil {
			return err
		}
		if as == "" && pushed != nil && !strings.Contains(said.String(), "crate: not landed") {
			change.Told(dir)
			return fmt.Errorf("%s did not enter the queue; the reason is above", sha[:7])
		}
		if as == "" {
			fmt.Fprintln(os.Stderr, notLandedText(sha, said.String()))
			return commandExit(1)
		}
	}
	if err := gitRun(io.Discard, "-C", repo, "fetch", "-q", "server", "main"); err != nil {
		return err
	}
	change.Told(dir)
	fmt.Printf("crate land: %s landed; main is %s on the server, and GitHub gets it once it is green\n", sha[:7], mustOut("-C", repo, "rev-parse", "--short", "server/main"))
	err = endLanded(dir, sha, as)
	switch there, gone := change.There(dir); {
	case err == nil:
		of := ""
		if branch != "" && mustOut("-C", repo, "for-each-ref", "refs/heads/"+branch) == "" {
			of = " and branch " + branch
		}
		fmt.Printf("crate land: %s removed, with its workspace%s; the repo is %s\n", dir, of, first)
	case errors.Is(err, system.ErrLeft):
		fmt.Fprintf(os.Stderr, "crate land: %s is gone, and %v\n", dir, err)
	case gone == nil && !there:
		fmt.Printf("crate land: %s is gone: another crate land of it ended it\n", dir)
	default:
		if !errors.Is(err, change.MainClone) {
			fmt.Fprintf(os.Stderr, "crate land: %s kept: %v\n", dir, err)
		}
		moveToMain(dir, sha)
	}
	fastForwardMain(first)
	return nil
}

// verdict is what the server says of a change now: the main commit it landed as last, "" for never, and whether it is in
// the queue.
func verdict(repo, sha string) (as string, inQueue bool, err error) {
	out, err := exec.Command("git", "-C", repo, "ls-remote", "server", "refs/landed/"+sha, "refs/queue/"+sha).CombinedOutput()
	if err != nil {
		return "", false, fmt.Errorf("the server does not answer: %s", strings.TrimSpace(string(out)))
	}
	for line := range strings.Lines(string(out)) {
		if at, ref, _ := strings.Cut(strings.TrimSpace(line), "\t"); ref == "refs/queue/"+sha {
			inQueue = true
		} else if ref == "refs/landed/"+sha {
			as = at
		}
	}
	return as, inQueue, nil
}

// serverRepo is the server's name of the repo that dir is of.
func serverRepo(dir string) string {
	return strings.TrimSuffix(path.Base(strings.TrimRight(mustOut("-C", dir, "remote", "get-url", "server"), "/")), ".git")
}

// answer waits until the change is out of the queue, and is the main commit it landed as, "" when it did not land. before is
// what the server said of it before it went in: still that, it is the answer to a land before this one. The queue moves main
// a while before it says so of the change, so one that main holds has its verdict to come, unless this push was rejected. A
// server that does not answer says nothing of the change. Each of the two is asked again for ten minutes.
func answer(repo, sha, before string, rejected bool) (string, error) {
	told, silent := false, time.Time{}
	for wait := 100 * time.Millisecond; ; wait = min(2*wait, 10*time.Second) {
		as, inQueue, err := verdict(repo, sha)
		if err == nil && !inQueue { // again, as the server may have read the two refs around the moment it wrote them
			as, inQueue, err = verdict(repo, sha)
		}
		if err == nil && !inQueue && as == before && !rejected {
			if err = gitRun(io.Discard, "-C", repo, "fetch", "-q", "server", "main"); err == nil && onMain(repo, sha) {
				err = errors.New("main holds it, and the server does not say yet that it landed")
			}
		}
		switch {
		case err != nil && silent.IsZero():
			silent = time.Now()
			fmt.Fprintf(os.Stderr, "crate land: %v; crate asks it again\n", err)
		case err != nil && time.Since(silent) > 10*time.Minute:
			return "", fmt.Errorf("whether %s landed is not known, so run crate land again later: %w", sha[:7], err)
		case err != nil:
		case !inQueue && as == before:
			return "", nil
		case !inQueue:
			return as, nil
		default:
			if silent = (time.Time{}); !told {
				fmt.Printf("crate land: %s is in the queue: waiting for its verdict\n", sha[:7])
				told = true
			}
		}
		time.Sleep(wait)
	}
}

// onMain says that main holds all that the change changes: the two merged are main as it is.
func onMain(repo, sha string) bool {
	merged, err := gitOut("-C", repo, "merge-tree", "--write-tree", "server/main", sha)
	return err == nil && merged == mustOut("-C", repo, "rev-parse", "server/main^{tree}")
}

// made is how HEAD's log begins for a commit that was made there, and not one that a new worktree, a pull or a reset gave.
var made = regexp.MustCompile(`(?m)^(commit|cherry-pick|revert|am)\b|^[^:]*\((pick|reword|edit|squash|fixup|continue)\)`)

// madeHere says that HEAD's commit sha was made in this checkout. A new worktree at main's tip is at one that landed too.
func madeHere(sha string) bool {
	for line := range strings.Lines(mustOut("log", "-g", "--format=%H %gs", "HEAD")) {
		if how, is := strings.CutPrefix(line, sha+" "); is && made.MatchString(how) {
			return true
		}
	}
	return false
}

// endLanded ends the checkout at dir, its folder and what it runs, when sha is all it holds. Else the error says why it is
// kept.
func endLanded(dir, sha, as string) error {
	w, err := openWorkspace()
	if err != nil {
		return err
	}
	if w.root != dir {
		return fmt.Errorf("it is at %s now", w.root)
	}
	return w.system(system.Spec{Kind: system.Work, Out: os.Stderr}).Land(context.Background(), sha, as)
}

// moveToMain moves HEAD's branch from sha to where it landed, with the edits that are in no file of the move, and writes over
// no file, an ignored one neither. One that has moved on since has a commit that did not land.
func moveToMain(dir, sha string) {
	if mustOut("-C", dir, "rev-parse", "HEAD") != sha {
		fmt.Fprintf(os.Stderr, "crate land: HEAD not moved to server/main: it is no longer at %s\n", sha[:7])
		return
	}
	move := []string{"-C", dir, "checkout", "-q", "--no-overwrite-ignore"}
	if branch := mustOut("-C", dir, "symbolic-ref", "-q", "--short", "HEAD"); branch != "" {
		move = append(move, "--no-track", "-B", branch, "server/main")
	} else {
		move = append(move, "--detach", "server/main")
	}
	var why strings.Builder
	if err := gitRun(&why, move...); err != nil {
		fmt.Fprintf(os.Stderr, "crate land: HEAD not moved to server/main:\n%s", why.String())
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

// fastForwardMain moves the repo's main checkout, its first worktree, to server/main when it has main checked out and
// the move is a clean fast-forward. One with its own commits, or with an edit or an
// ignored file where main has one, stays.
func fastForwardMain(dir string) {
	if dir == "" {
		return
	}
	if head, _ := gitOut("-C", dir, "symbolic-ref", "-q", "HEAD"); head != "refs/heads/main" {
		return
	}
	var why strings.Builder
	if err := gitRun(&why, "-C", dir, "merge", "-q", "--ff-only", "--no-overwrite-ignore", "server/main"); err != nil {
		fmt.Fprintf(os.Stderr, "crate land: %s not moved:\n%s", dir, why.String())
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
