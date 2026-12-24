package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/gate"
	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("status", statusVerb) }

const statusUsage = "crate status [-all] [<folder>]"

// statusVerb is one table of the machine's workspaces: what each is now and what the timer does with it next, by the facts
// that crate round reads. What crate cannot tell, and what has no owner, is said below it. It changes nothing.
func statusVerb(args []string) error {
	flags := flag.NewFlagSet("status", flag.ContinueOnError)
	all := flags.Bool("all", false, "")
	if err := parseFlags(flags, statusUsage, args); err != nil {
		return err
	}
	if flags.NArg() > 1 {
		return usagef("%s", statusUsage)
	}
	things, err := system.Inventory(context.Background())
	if err != nil {
		return err
	}
	folders, err := changes(things, flags.Arg(0))
	if err != nil {
		return err
	}
	rows, notes := make([]string, len(folders)), make([]string, len(folders))
	var each sync.WaitGroup
	for i, folder := range folders {
		each.Go(func() { rows[i], notes[i] = row(folder, things, time.Now()) })
	}
	each.Wait()
	if len(rows) == 0 {
		fmt.Println("no workspace")
	} else {
		table := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "WORKSPACE\tSTATE\tLEVEL\tLAST USED\tNEXT\tFOLDER")
		for _, r := range rows {
			fmt.Fprintln(table, r)
		}
		table.Flush()
		fmt.Print(strings.Join(notes, ""))
		if time.Since(change.LastRound()) > 2*time.Hour {
			fmt.Println("nothing stops or goes by itself here now: no crate round -act ran in the last two hours")
		}
	}
	if only := flags.Arg(0); only == "" {
		printSent("")
	} else if only, err := filepath.Abs(only); err == nil {
		printSent(only)
	}
	if flags.NArg() == 0 {
		printUnowned(unowned(things), *all)
	}
	return nil
}

// printSent says of each change that crate land sent, or of the one of a folder, what became of it. It is what the server's logs
// say, and with none on this machine, what the server answers.
func printSent(only string) {
	for _, s := range change.AllSent() {
		if only != "" && only != s.Folder {
			continue
		}
		said := gate.Said(s.Repo, s.Sha)
		if said == "" {
			switch as, inQueue, err := verdict(s.Folder, s.Sha); {
			case err != nil:
				said = "was sent, and " + strings.ReplaceAll(err.Error(), "\n", " ")
			case inQueue:
				said = "is in the queue"
			case as != "":
				said = "landed as " + as[:min(12, len(as))]
			default:
				said = "did not land. Why is in its log on the server"
			}
		}
		fmt.Printf("sent from %s: %.7s %s\n", s.Folder, s.Sha, said)
	}
}

// row is a workspace's line of the table, and what is to be said below it.
func row(folder string, things []system.Thing, now time.Time) (line, notes string) {
	f, name := system.Read(things, folder, false), system.NameOf(things, folder)
	note := func(text string) {
		notes += "  " + name + ": " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n    ") + "\n"
	}
	state := map[bool]string{false: "stopped", true: "running"}[f.Running]
	users := change.Users(name)
	if len(users) > 0 {
		state = "in use"
		note("in it now: " + strings.Join(users, ", "))
	}
	used := "-"
	if !f.Last.IsZero() {
		used = span(now.Sub(f.Last)) + " ago"
	} else if f.There {
		used = "not known"
	}
	s := (&workspace{root: folder, name: name}).system(system.Spec{Kind: system.Work})
	level := "-"
	if f.There && !system.OfQueue(folder) { // a check is made anew each time
		same, err := s.Same(context.Background(), things)
		if level = map[bool]string{false: "no", true: "yes"}[same]; err != nil {
			level = "not known"
			note(err.Error())
		}
	}
	next := "-"
	switch do, when := f.Next(now); {
	case !f.There && !f.Gone:
		next, folder = "not known", folder+" (not known)"
		note(change.Decide(f, now).Why)
	case do != change.Nothing && !(system.OfQueue(folder) && len(users) > 0):
		next = map[change.Do]string{change.Stop: "stops", change.Remove: "is removed"}[do] + " " + map[bool]string{false: "in " + span(when.Sub(now)), true: "now"}[!when.After(now)]
	}
	if f.Gone {
		folder += " (gone)"
	}
	return strings.Join([]string{name, state, level, used, next, folder}, "\t"), notes
}

// span is a time as a person says it.
func span(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// nameless is a volume that podman named by itself.
var nameless = regexp.MustCompile("^[0-9a-f]{64}$")

// printUnowned names what no workspace owns, a line for each kind: a few of each, or all.
func printUnowned(things []system.Thing, all bool) {
	if len(things) == 0 {
		return
	}
	fmt.Printf("%d things with no owner, which crate never touches:\n", len(things))
	names, bare := map[string][]string{}, map[string]int{}
	for _, t := range things {
		if nameless.MatchString(t.Name) && !all {
			bare[t.Kind]++
		} else {
			names[t.Kind] = append(names[t.Kind], t.Name)
		}
	}
	for _, kind := range system.Kinds {
		has := names[kind]
		slices.Sort(has)
		var more []string
		if few := 4; len(has) > few && !all {
			more = append(more, fmt.Sprintf("%d more (crate status -all)", len(has)-few))
			has = has[:few]
		}
		if n := bare[kind]; n > 0 {
			more = append(more, fmt.Sprintf("%d with no name of their own", n))
		}
		if text := strings.Join(append(slices.Clone(has), more...), ", "); text != "" {
			fmt.Printf("  %-9s %4d: %s\n", kind, len(names[kind])+bare[kind], text)
		}
	}
}
