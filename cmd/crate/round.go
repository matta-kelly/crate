package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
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

// look says of each change, or of one, what it is and what the timer does with it now, or at -at. round then does it.
func look(verb string, args []string) error {
	usage := "crate " + verb + " [-id <id>] [-at <RFC3339>]"
	flags := flag.NewFlagSet(verb, flag.ContinueOnError)
	only, at := flags.String("id", "", ""), flags.String("at", "", "")
	if err := parseFlags(flags, usage, args); err != nil {
		return err
	}
	now, err := time.Now(), error(nil)
	if *at != "" {
		now, err = time.Parse(time.RFC3339, *at)
	}
	if err != nil || flags.NArg() > 0 {
		return usagef("%s", usage)
	}
	things, err := system.Inventory(context.Background())
	if err != nil {
		return err
	}
	seen, others := map[change.ID]bool{}, 0
	for _, t := range things {
		if id := t.ID(); id == "" {
			others++
		} else if !seen[id] && (*only == "" || *only == string(id)) {
			seen[id] = true
			err = errors.Join(err, tend(context.Background(), id, things, now, verb == "round", *at == ""))
		}
	}
	fmt.Printf("%d changes, and %d things with no id, which crate never touches\n", len(seen), others)
	return err
}

// tend says what one change is and what the timer does with it. With act it reads it again, alone in it, and does that: a
// change in use is left for the next round, and is there. What a look finds is kept only when it is of now.
func tend(ctx context.Context, id change.ID, things []system.Thing, now time.Time, act, keep bool) (err error) {
	var held *change.Held
	if act {
		soon, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if held, err = change.Hold(soon, id, system.NameOf(things, id), true); err != nil {
			fmt.Printf("%s: left for the next round: %v\n", id, err)
			return change.Seen(id)
		}
		defer held.Release()
		if things, err = system.Inventory(ctx); err != nil {
			return err
		}
		if len(system.Of(things, id)) == 0 {
			return held.Forget() // it ended since
		}
	}
	f := system.Read(things, id)
	a := change.Decide(f, now)
	fmt.Printf("%s: folder %q, running %v, last use or edit %s: %s. %s\n", id, f.Folder, f.Running, f.Last.Format(time.RFC3339), a.Do, a.Why)
	for _, t := range system.Of(things, id) {
		fmt.Printf("  %s %s\n", t.Kind, t.Name)
	}
	if !act {
		return nil
	}
	if keep {
		err = held.Looked(a)
	}
	if err == nil && a.Do == change.Stop {
		err = system.Stop(ctx, held, things)
	} else if err == nil && a.Do == change.Remove {
		err = system.Remove(ctx, held, a.Proof, router.New(machine.Default()), os.Stdout)
	}
	return err
}
