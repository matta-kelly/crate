package main

import (
	"context"
	"flag"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/limit"
)

func init() { register("down", downVerb) }

const downUsage = "crate [-C <path>] down [-id <id>]"

// downVerb ends what this folder's change runs and keeps, its data too, once no command runs in it. -id names a change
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
	if *id == "" {
		w, err := openWorkspace()
		if err != nil {
			return err
		}
		home, err := change.Open(w.root)
		if err != nil {
			return err
		}
		*id = string(home.ID)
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
	return end(ctx, held, change.Asked(held.ID))
}
