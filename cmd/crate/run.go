package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"regexp"

	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("run", runVerb) }

const runUsage = "crate [-C <path>] run [--no-setup] [-e <NAME>]... [--] <argv...>"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// passable says that each of the names that a verb's -e gives is a name, and is set here.
func passable(verb, usage string, names []string) error {
	for _, name := range names {
		if !envName.MatchString(name) {
			return usagef("%s", usage)
		}
		if _, ok := os.LookupEnv(name); !ok {
			return fmt.Errorf("%s -e %s: %s is not set here, so there is nothing to pass", verb, name, name)
		}
	}
	return nil
}

// runVerb runs argv in the tools member, once the workspace is what its folder asks for now, and after [tools] fetch. Nothing
// changes the workspace while it runs. Each -e NAME passes the host's NAME by its name alone, so a secret's value is
// never in argv, where ps shows it. A NAME the host has not set is refused, named. --no-setup is the way in when setup
// fails: it leaves setup out, and says so.
func runVerb(args []string) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	noSetup := flags.Bool("no-setup", false, "")
	var env []string
	flags.Func("e", "", func(name string) error { env = append(env, name); return nil })
	if err := parseFlags(flags, runUsage, args); err != nil {
		return err
	}
	if err := passable("run", runUsage, env); err != nil {
		return err
	}
	args = flags.Args()
	if len(args) == 0 {
		return usagef("%s", runUsage)
	}
	w, err := openWorkspace()
	if err != nil {
		return err
	}
	s := w.system(system.Spec{Kind: system.Work, Out: os.Stderr, Command: true, NoSetup: *noSetup})
	held, err := s.Level(context.Background())
	if err != nil {
		return err
	}
	defer held.Release()
	defer held.Share() // it was in use until now
	// what the check reads from a private registry, fetched as the merge queue's check fetches it, so a run is that check
	if err := s.Fetch(context.Background(), os.Stderr); err != nil {
		return err
	}
	code, err := s.Run(context.Background(), args, env, os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return commandExit(code)
	}
	return nil
}
