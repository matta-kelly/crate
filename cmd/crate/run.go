package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"regexp"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("run", runVerb) }

const runUsage = "crate [-C <path>] run [-e <NAME>]... [--] <argv...>"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// runVerb runs argv in the tools member, after [tools] fetch. Each -e NAME passes the host's NAME by its name alone, so a secret's value is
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
	s := w.system(system.Work, os.Stderr, nil, nil)
	made, err := s.Made()
	if err != nil {
		return err
	}
	if !made {
		if err := s.Hold(); err != nil {
			return err
		}
		if err := s.Image(context.Background()); err != nil {
			_ = s.Remove(nil)
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), limit.Up())
		defer cancel()
		if err := s.Up(ctx); err != nil {
			return err
		}
	}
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
