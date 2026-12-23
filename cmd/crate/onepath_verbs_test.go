package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

// OnePath is crate with up, run, down and the end of a land on the one path (internal/change, internal/system's Level).
// The installed verbs are still on the old one. When they move, this file goes, and the tests run the built crate.
func OnePath(args []string) int {
	verbs["up"] = func([]string) error {
		_, _, held, err := onePathLevel()
		if err == nil {
			held.Release()
		}
		return err
	}
	verbs["run"] = func(args []string) error {
		_, s, held, err := onePathLevel()
		if err != nil {
			return err
		}
		defer held.Release()
		defer held.Share()
		code, err := s.Run(context.Background(), args, nil, nil, os.Stdout, os.Stderr)
		if err == nil && code != 0 {
			err = commandExit(code)
		}
		return err
	}
	verbs["down"] = onePathDown
	verbs["landed"] = onePathLanded
	return run(args)
}

func onePathSystem() (*workspace, *change.Home, *system.System, error) {
	w, err := openWorkspace()
	if err != nil {
		return nil, nil, nil, err
	}
	home, err := change.Open(w.root)
	return w, &home, system.New(machine.Default(), system.Spec{Kind: system.Work, Name: w.name, Checkout: w.root, Out: os.Stderr,
		Router: router.New(machine.Default()), Mounts: gitMounts(w.root), Image: os.Getenv("CRATE_ONE_PATH")}), err
}

func onePathLevel() (*workspace, *system.System, *change.Held, error) {
	w, home, s, err := onePathSystem()
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit.Up())
	defer cancel()
	held, err := s.Level(ctx, home)
	return w, s, held, err
}

func onePathDown(args []string) error {
	flags := flag.NewFlagSet("down", flag.ContinueOnError)
	id := flags.String("id", "", "")
	if err := parseFlags(flags, "down [-id <id>]", args); err != nil {
		return err
	}
	var before []string
	if *id == "" {
		w, home, s, err := onePathSystem()
		if err != nil {
			return err
		}
		if home.ID == "" {
			if err := home.Keep(w.name); err != nil {
				return err
			}
		}
		*id = string(home.ID)
		if before, err = s.Names(); err != nil {
			return err
		}
	}
	held, err := change.Hold(context.Background(), change.ID(*id), true)
	if err != nil {
		return err
	}
	defer held.Release()
	return system.Remove(context.Background(), held, change.Asked(held.ID), before, router.New(machine.Default()))
}

// onePathLanded is what land does once the server has said that the commit landed: the change ends if it is whole there,
// else it is stopped and kept.
func onePathLanded(args []string) error {
	w, home, _, err := onePathSystem()
	if err != nil {
		return err
	}
	ctx := context.Background()
	held, err := change.Hold(ctx, home.ID, true)
	if err != nil {
		return err
	}
	defer held.Release()
	things, err := system.Inventory(ctx)
	if err != nil {
		return err
	}
	if err := system.Stop(ctx, held, things); err != nil {
		return err
	}
	proof, err := home.Landed(args[0])
	if err != nil {
		fmt.Printf("kept: %v\n", err)
		return nil
	}
	first := mainCheckout()
	err = system.Remove(ctx, held, proof, nil, router.New(machine.Default()))
	return errors.Join(err, exec.Command("git", "-C", first, "worktree", "remove", w.root).Run())
}
