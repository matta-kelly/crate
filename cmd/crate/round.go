package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

func init() {
	register("status", func(args []string) error { return look("status", args, false) })
	register("round", func(args []string) error { return look("round", args, true) })
}

// look reads every change on this machine and says its state and what the timer does with it now. round, the timer's
// verb, then does it. -at takes another time for now.
func look(verb string, args []string, act bool) error {
	usage := "crate " + verb + " [-at <RFC3339>]"
	flags := flag.NewFlagSet(verb, flag.ContinueOnError)
	at := flags.String("at", "", "")
	if err := parseFlags(flags, usage, args); err != nil {
		return err
	}
	now := time.Now()
	if *at != "" {
		var err error
		if now, err = time.Parse(time.RFC3339, *at); err != nil {
			return usagef("%s: %v", usage, err)
		}
	}
	ctx := context.Background()
	things, err := system.Inventory(ctx)
	if err != nil {
		return err
	}
	var ids []change.ID
	others := map[string]int{}
	for _, t := range things {
		if id := t.ID(); id == "" {
			others[t.Kind]++
		} else if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var failed error
	for _, id := range ids {
		f := facts(id, things)
		actions := change.Decide(f, now)
		say(os.Stdout, f, system.Of(things, id), actions)
		if act && len(actions) > 0 {
			if err := carryOut(ctx, id, now); err != nil {
				failed = errors.Join(failed, fmt.Errorf("%s: %w", id, err))
			}
		}
	}
	fmt.Printf("%d changes. With no id, so never touched: %d pods, %d containers, %d volumes, %d networks\n",
		len(ids), others["pod"], others["container"], others["volume"], others["network"])
	return failed
}

// facts is what is known of the change, of the things podman keeps.
func facts(id change.ID, things []system.Thing) change.Facts {
	f := change.Facts{ID: id, Used: change.Used(id), Absent: change.Absent(id)}
	var repos []string
	running, started := false, time.Time{}
	for _, t := range system.Of(things, id) {
		if !slices.Contains(repos, t.Repo()) {
			repos = append(repos, t.Repo())
		}
		if t.Running {
			running = true
			if t.Started.After(started) {
				started = t.Started
			}
		}
	}
	f.Running = change.Known(running)
	if used, ok := f.Used.Get(); (ok && started.After(used)) || (f.Used.IsGone() && !started.IsZero()) {
		f.Used = change.Known(started)
	}
	for i, repo := range repos {
		listed, folder := change.Find(repo, id)
		if _, ok := listed.Get(); ok || i == 0 || f.Listed.IsGone() {
			f.Listed, f.Folder = listed, folder
		}
		if ok, known := listed.Get(); known && ok {
			break
		}
	}
	return f
}

func say(out io.Writer, f change.Facts, things []system.Thing, actions []change.Action) {
	state := "stopped"
	if running, _ := f.Running.Get(); running {
		state = "running"
	}
	switch {
	case f.Listed.IsGone():
		state += ", in no worktree list"
	case f.Folder.IsGone():
		state += ", no folder"
	default:
		if _, ok := f.Folder.Get(); !ok {
			state += ", cannot tell"
		}
	}
	var names, does []string
	for _, t := range things {
		if t.Kind == "network" {
			names = append(names, t.Name)
		}
	}
	for _, a := range actions {
		does = append(does, fmt.Sprintf("%s (%s)", a.Do, a.Why))
	}
	if len(does) == 0 {
		does = []string{"nothing"}
	}
	fmt.Fprintf(out, "%s %s: %s; folder %v; last use %v; %d things; does %s\n", f.ID, strings.Join(names, ","), state,
		f.Folder, f.Used, len(things), strings.Join(does, ", "))
}

// carryOut decides again with the change's lock held, on facts read under it, and does that. A change in use is left for
// the next round.
func carryOut(ctx context.Context, id change.ID, now time.Time) error {
	soon, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	held, err := change.Hold(soon, id)
	if err != nil {
		fmt.Printf("%s: left for the next round: %v\n", id, err)
		return nil
	}
	defer held.Release()
	things, err := system.Inventory(ctx)
	if err != nil {
		return err
	}
	for _, a := range change.Decide(facts(id, things), now) {
		if a.Do == change.Stop || a.Do == change.Remove {
			if err := held.Alone(soon); err != nil {
				fmt.Printf("%s: left for the next round: %v\n", id, err)
				return nil
			}
		}
		switch a.Do {
		case change.NoteAbsent:
			err = held.NoteAbsent(now)
		case change.ClearAbsent:
			err = held.NoteAbsent(time.Time{})
		case change.Stop:
			err = system.Stop(ctx, held, things)
		case change.Remove:
			err = end(ctx, held, a.Proof)
		}
		if err != nil {
			return err
		}
		fmt.Printf("%s: did %s\n", id, a.Do)
	}
	return nil
}

// end removes what the ended change owns, and names each thing it removed.
func end(ctx context.Context, held *change.Held, proof change.Ended) error {
	removed, err := system.Remove(ctx, held, proof, router.New(machine.Default()))
	for _, t := range removed {
		fmt.Fprintf(os.Stderr, "crate: removed the %s %s\n", t.Kind, t.Name)
	}
	return err
}
