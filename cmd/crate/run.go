package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"regexp"

	"github.com/matta-kelly/crate/internal/limit"
)

func init() { register("run", runVerb) }

const runUsage = "crate [-C <path>] run [-e <NAME>]... [--] <argv...>"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// runVerb brings the workspace level with its folder, then runs argv in its tools member, after [tools] fetch. Each -e NAME passes the host's NAME by its name alone, so a secret's value is
// never in argv, where ps shows it. A NAME the host has not set is refused, named.
func runVerb(args []string) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	var env []string
	flags.Func("e", "", func(name string) error { env = append(env, name); return nil })
	if err := parseFlags(flags, runUsage, args); err != nil {
		return err
	}
	for _, name := range env {
		if !envName.MatchString(name) {
			return usagef("%s", runUsage)
		}
		if _, ok := os.LookupEnv(name); !ok {
			return fmt.Errorf("run -e %s: %s is not set here, so there is nothing to pass", name, name)
		}
	}
	args = flags.Args()
	if len(args) == 0 {
		return usagef("%s", runUsage)
	}
	w, err := openWorkspace()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit.Up())
	defer cancel()
	s, held, err := w.level(ctx, os.Stderr, nil)
	if err != nil {
		return err
	}
	defer held.Release()
	// from here the workspace is this command's too: nobody stops or changes it until the command ends
	if err := held.Share(ctx); err != nil {
		return err
	}
	defer held.Touch()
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
