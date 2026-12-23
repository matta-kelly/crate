package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("down", downVerb) }

const downUsage = "crate [-C <path>] down [-id <id>]"

// downVerb ends what this folder's change runs and keeps, its data too, once no command runs in it, and what has
// this folder's exact names from before there were ids. -id names a change
// whose folder is gone, as crate status shows it.
func downVerb(args []string) error {
	flags := flag.NewFlagSet("down", flag.ContinueOnError)
	id := flags.String("id", "", "")
	if err := parseFlags(flags, downUsage, args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return usagef("%s", downUsage)
	}
	var before system.Names
	if *id == "" {
		w, err := openWorkspace()
		if err != nil {
			return err
		}
		if err := w.home.Make(); err != nil {
			return err
		}
		*id = string(w.home.ID)
		s := w.system(system.Work, os.Stderr, nil, nil)
		s.Own(&w.home)
		if before, err = s.Names(); err != nil {
			fmt.Fprintf(os.Stderr, "crate: what this folder made before there were ids is not known, so it stays: %v\n", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit.Up())
	defer cancel()
	held, err := change.Hold(ctx, change.ID(*id))
	if err != nil {
		return err
	}
	defer held.Release()
	if err := held.Alone(ctx); err != nil {
		return err
	}
	return end(ctx, held, change.Asked(held.ID), before)
}
