package main

import (
	"context"
	"os"

	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("down", downVerb) }

const downUsage = "crate [-C <path>] down"

// downVerb ends all that this checkout's workspace runs, and its data. It never touches the folder.
func downVerb(args []string) error {
	args, err := operands("down", downUsage, args)
	if err != nil {
		return err
	}
	if len(args) > 0 {
		return usagef("%s", downUsage)
	}
	w, err := openWorkspace()
	if err != nil {
		return err
	}
	return w.system(system.Spec{Kind: system.Work, Out: os.Stderr}).Down(context.Background(), &w.home)
}
