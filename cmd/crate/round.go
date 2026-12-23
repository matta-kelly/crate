package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

func init() {
	register("status", func(args []string) error { return look("status", args) })
	register("round", func(args []string) error { return look("round", args) })
}

// look says of each change, or of the one of a folder, what it is and what the timer does with it now, or at -at. round
// then does it, but for another time than now it only says.
func look(verb string, args []string) error {
	usage := "crate " + verb + " [-at <RFC3339>] [<folder>]"
	flags := flag.NewFlagSet(verb, flag.ContinueOnError)
	at := flags.String("at", "", "")
	if err := parseFlags(flags, usage, args); err != nil {
		return err
	}
	now, only, err := time.Now(), "", error(nil)
	if *at != "" {
		now, err = time.Parse(time.RFC3339, *at)
	}
	if err != nil || flags.NArg() > 1 {
		return usagef("%s", usage)
	}
	if flags.NArg() == 1 {
		if only, err = filepath.Abs(flags.Arg(0)); err != nil {
			return err
		}
	}
	things, err := system.Inventory(context.Background())
	if err != nil {
		return err
	}
	seen, others := map[string]bool{}, 0
	for _, t := range things {
		if folder := t.Folder(); folder == "" {
			others++
		} else if !seen[folder] && (only == "" || only == folder) {
			seen[folder] = true
			err = errors.Join(err, tend(context.Background(), folder, things, now, verb == "round" && *at == ""))
		}
	}
	fmt.Printf("%d changes, and %d things of no folder, which crate never touches\n", len(seen), others)
	return err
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
	fmt.Printf("%s: there %v, running %v, last use or edit %s: %s. %s\n", folder, f.There, f.Running, f.Last.Format(time.RFC3339), a.Do, a.Why)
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
