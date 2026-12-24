package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/matta-kelly/crate/internal/gate"
)

func init() {
	register("hook", hookVerb)
	register("queue", queueVerb)
	for name, run := range repoVerbs {
		register(name, repoVerb(name, run))
	}
}

const (
	hookUsage  = "crate hook <pre-receive|post-receive>"
	queueUsage = "crate queue <bare repo> [jump <sha> | run]"
)

// hookVerb runs one of crate's git hooks in the bare repo git runs it in, on the ref lines git gives on stdin.
// pre-receive is the queue's door; post-receive puts what came in on the queue and, unless the push asks with
// -o crate.wait=no, prints each change's output until its verdict.
func hookVerb(args []string) error {
	args, err := operands("hook", hookUsage, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return usagef("%s", hookUsage)
	}
	r, err := gate.Open(".")
	if err != nil {
		return err
	}
	var updates []gate.Update
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		if f := strings.Fields(scan.Text()); len(f) == 3 {
			updates = append(updates, gate.Update{Old: f[0], New: f[1], Ref: f[2]})
		}
	}
	switch args[0] {
	case "pre-receive":
		refused := r.Admit(updates)
		for _, why := range refused {
			fmt.Fprintf(os.Stderr, "crate: %s\n", why)
		}
		if len(refused) > 0 {
			return commandExit(1)
		}
		return nil
	case "post-receive":
		_, err := r.Received(updates, !pushOption("crate.wait=no"), os.Stdout)
		return err
	default:
		return usagef("%s", hookUsage)
	}
}

// pushOption says the push gave the option, as git hands push options to its hooks.
func pushOption(option string) bool {
	n, _ := strconv.Atoi(os.Getenv("GIT_PUSH_OPTION_COUNT"))
	for i := range n {
		if os.Getenv("GIT_PUSH_OPTION_"+strconv.Itoa(i)) == option {
			return true
		}
	}
	return false
}

// queueVerb shows a repo's queue, puts a change first, or runs the repo's worker.
func queueVerb(args []string) error {
	args, err := operands("queue", queueUsage, args)
	if err != nil {
		return err
	}
	if len(args) < 1 {
		return usagef("%s", queueUsage)
	}
	r, err := gate.Open(args[0])
	if err != nil {
		return err
	}
	switch {
	case len(args) == 1:
		return r.Queue(os.Stdout)
	case len(args) == 2 && args[1] == "run":
		return r.Work(os.Stdout)
	case len(args) == 3 && args[1] == "jump":
		sha, err := r.Resolve(args[2])
		if err != nil {
			return err
		}
		if err := r.Jump(sha); err != nil {
			return err
		}
		fmt.Printf("crate: %s is first in the queue; every run starts again behind it\n", sha[:12])
		_, side, err := r.StartWorker()
		return errors.Join(err, side)
	default:
		return usagef("%s", queueUsage)
	}
}

// repoVerbs are the verbs that do one job of a bare repo, each crate <name> <bare repo>. Its output is the run's;
// started by the gate, in the background, it goes to <bare>/crate/<name>/run.log.
var repoVerbs = map[string]func(*gate.Repo, io.Writer) error{
	"postsubmit": (*gate.Repo).Postsubmit, // the slow sets on main as it stands: green releases main, red reverts it
	"ship":       (*gate.Repo).Ship,       // the green main's apps, each image a check kept with its run files
	"cache":      (*gate.Repo).Cache,      // the dev images this machine holds, and the green main's as :main
	"images":     (*gate.Repo).Images,     // the declared images
	"artifacts":  (*gate.Repo).Artifacts,  // the declared artifacts
	"npm":        (*gate.Repo).Npm,        // each npm version, on its GitHub release
}

// repoVerb is the verb name of repoVerbs: a run that failed has said why, so crate exits 1 and adds nothing.
func repoVerb(name string, run func(*gate.Repo, io.Writer) error) verb {
	return func(args []string) error {
		usage := "crate " + name + " <bare repo>"
		args, err := operands(name, usage, args)
		if err != nil {
			return err
		}
		if len(args) != 1 {
			return usagef("%s", usage)
		}
		r, err := gate.Open(args[0])
		if err != nil {
			return err
		}
		if run(r, os.Stdout) != nil {
			return commandExit(1)
		}
		return nil
	}
}
