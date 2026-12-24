package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("round", roundVerb) }

const roundUsage = "crate round [-at <RFC3339>] [<folder>]"

// roundVerb says of each change, or of the one of a folder, what it is and what the timer does with it, and does it when the
// machine file has [round] act. For another time than now (-at) it only says.
func roundVerb(args []string) error {
	flags := flag.NewFlagSet("round", flag.ContinueOnError)
	at := flags.String("at", "", "")
	if err := parseFlags(flags, roundUsage, args); err != nil {
		return err
	}
	now, err := time.Now(), error(nil)
	if *at != "" {
		now, err = time.Parse(time.RFC3339, *at)
	}
	if err != nil || flags.NArg() > 1 {
		return usagef("%s", roundUsage)
	}
	act, err := roundActs()
	if err != nil {
		return err
	}
	things, err := system.Inventory(context.Background())
	if err != nil {
		return err
	}
	folders, err := changes(things, flags.Arg(0))
	for _, folder := range folders {
		err = errors.Join(err, tend(context.Background(), folder, things, now, act && *at == ""))
	}
	if flags.Arg(0) == "" {
		err = errors.Join(err, devimage.Round(context.Background(), now, act && *at == "", os.Stdout))
	}
	fmt.Printf("%d changes, and %d things of no folder, which crate never touches\n", len(folders), len(unowned(things)))
	if !act {
		fmt.Println(onlySays())
	}
	return err
}

// roundActs is the machine file's [round] act.
func roundActs() (bool, error) {
	cfg, err := machine.Read(machine.Path())
	if err != nil {
		return false, err
	}
	return cfg.RoundActs, nil
}

func onlySays() string {
	return "crate round only lists, and stops and removes nothing: [round] act is not true in " + machine.Path()
}

// changes are the folders that own something, or the one asked for when it does, in order.
func changes(things []system.Thing, only string) (folders []string, err error) {
	if only != "" {
		if only, err = filepath.Abs(only); err != nil {
			return nil, err
		}
	}
	for _, t := range things {
		if folder := t.Folder(); folder != "" && (only == "" || only == folder) {
			folders = append(folders, folder)
		}
	}
	slices.Sort(folders)
	return slices.Compact(folders), nil
}

func unowned(things []system.Thing) []system.Thing {
	return slices.DeleteFunc(slices.Clone(things), func(t system.Thing) bool { return t.Folder() != "" })
}

// tend says what one change is and what the timer does with it. With act it reads it again, alone in it, and does that: a
// change in use is left for the next round, and is there.
func tend(ctx context.Context, folder string, things []system.Thing, now time.Time, act bool) (err error) {
	var held *change.Held
	if act {
		soon, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if held, err = change.Hold(soon, folder, system.NameOf(things, folder), true); err != nil {
			fmt.Printf("%s: left for the next round: %v\n", folder, err)
			return change.Seen(folder)
		}
		defer held.Release()
		if things, err = system.Inventory(ctx); err != nil {
			return err
		}
		if len(system.Of(things, folder)) == 0 {
			return held.Forget() // it ended since
		}
	}
	f := system.Read(things, folder)
	a := change.Decide(f, now)
	last := "not known"
	if !f.Last.IsZero() {
		last = f.Last.Format(time.RFC3339)
	}
	fmt.Printf("%s: there %v, running %v, last use or edit %s: %s. %s\n", folder, f.There, f.Running, last, a.Do, a.Why)
	for _, t := range system.Of(things, folder) {
		fmt.Printf("  %s %s\n", t.Kind, t.Name)
	}
	if !act {
		return nil
	}
	err = held.Looked(a)
	if err == nil && a.Do == change.Stop {
		err = system.Stop(ctx, held, things)
	} else if err == nil && a.Do == change.Remove {
		err = system.Remove(ctx, held, a.Proof, router.New(machine.Default()), os.Stdout)
	}
	return err
}
