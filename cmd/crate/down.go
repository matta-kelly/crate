package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("down", downVerb) }

const downUsage = "crate [-C <path>] down [<path of a folder that is gone>]"

// downVerb ends all that this checkout's workspace runs, and its data. It never touches the folder. With a path, it ends
// the workspace of a folder that was there and is not.
func downVerb(args []string) error {
	args, err := operands("down", downUsage, args)
	if err != nil {
		return err
	}
	if len(args) > 1 {
		return usagef("%s", downUsage)
	}
	if len(args) == 1 {
		return downLeft(args[0])
	}
	w, err := openWorkspace()
	if err != nil {
		return err
	}
	return w.system(system.Spec{Kind: system.Work, Out: os.Stderr}).Down(context.Background(), false)
}

func downLeft(path string) error {
	folder, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	things, err := system.Inventory(context.Background())
	if err != nil {
		return err
	}
	w := workspace{root: folder, name: system.NameOf(things, folder)}
	if w.name == "" {
		return fmt.Errorf("crate has nothing of the folder %s", folder)
	}
	return w.system(system.Spec{Kind: system.Work, Out: os.Stderr}).Down(context.Background(), true)
}
