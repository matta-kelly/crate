package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/process"
)

// The labels on all that a workspace makes. A thing with no id is no change's, whatever its name is.
const (
	idLabel         = "crate.id"
	nameLabel       = "crate.name" // the workspace's
	folderLabel     = "crate.folder"
	adminLabel      = "crate.git"        // the folder's own git directory, which knows where a worktree was moved to
	keyLabel        = "crate.key"        // what it was made from
	containersLabel = "crate.containers" // a pod's, by name
)

// The kinds of a thing. A half is a container that a killed podman left in its storage: it never ran, and has no label. A
// step is no thing of podman's, but a part of a workspace all the same (Level).
const podKind, containerKind, halfKind, volumeKind, networkKind, stepKind = "pod", "container", "half", "volume", "network", "step"

// Thing is one thing podman keeps. A pod's containers are no things of their own.
type Thing struct {
	Kind, Name string
	Ref        string // what podman knows it by for good: its id, or a volume's name
	Labels     map[string]string
	Running    bool // something of it runs
	Whole      bool // all of it runs
}

// ID is the change it belongs to, "" for none.
func (t Thing) ID() change.ID { return change.ID(t.Labels[idLabel]) }

// Inventory is all that podman keeps on this machine, pods first. A list that fails, or is no list, fails the whole: half
// an answer reads as things that are gone.
func Inventory(ctx context.Context) ([]Thing, error) {
	ctx = process.EnsureBudget(ctx, limit.Busy())
	asks := [][]string{{podKind, "pod", "ps"}, {containerKind, "ps", "-a", "--external"}, {volumeKind, "volume", "ls"}, {networkKind, "network", "ls"}}
	lists, errs := make([][]Thing, len(asks)), make([]error, len(asks))
	var all sync.WaitGroup
	for i, ask := range asks {
		all.Go(func() { lists[i], errs[i] = list(ctx, ask[0], ask[1:]) })
	}
	all.Wait()
	return slices.Concat(lists...), errors.Join(errs...)
}

func list(ctx context.Context, kind string, args []string) (things []Thing, err error) {
	out, err := lookup(ctx, append(args, "--format", "json")...)
	if err != nil {
		return nil, err
	}
	var rows []struct { // Go takes a network's keys, which are in lower case, as these too
		ID, Name, State, Status, Pod string
		Names                        []string
		Labels                       map[string]string
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil || rows == nil {
		return nil, fmt.Errorf("podman %s gave no list, but %q (%v)", strings.Join(args, " "), out, err)
	}
	for _, r := range rows {
		t := Thing{Kind: kind, Name: r.Name, Ref: r.ID, Labels: r.Labels, Whole: true}
		switch kind {
		case podKind:
			t.Running, t.Whole = r.Status == "Running" || r.Status == "Degraded", r.Status == "Running"
		case containerKind:
			t.Name, t.Running, t.Whole = strings.Join(r.Names, ","), r.State == "running", r.State == "running"
			if r.State == "storage" {
				t.Kind = halfKind
			}
		case volumeKind:
			t.Ref = r.Name
		}
		if r.Pod == "" || t.Kind == halfKind {
			things = append(things, t)
		}
	}
	return things, nil
}

// Of is the things of one change.
func Of(things []Thing, id change.ID) []Thing {
	return slices.DeleteFunc(slices.Clone(things), func(t Thing) bool { return id == "" || t.ID() != id })
}

// Read is what is known of the change now, with the things podman keeps.
func Read(things []Thing, id change.ID) change.Facts {
	var folders, admins []string
	things = Of(things, id)
	for _, t := range things {
		folders, admins = append(folders, t.Labels[folderLabel]), append(admins, t.Labels[adminLabel])
	}
	f := change.Read(id, folders, admins)
	f.Running = slices.ContainsFunc(things, func(t Thing) bool { return t.Running })
	return f
}

// Stop stops all that runs of the change held. Its data stays.
func Stop(ctx context.Context, held *change.Held, things []Thing) error {
	return held.While(networkKind, change.Note(held.ID, networkKind), func() (err error) {
		for _, t := range Of(things, held.ID) {
			how := map[string]string{podKind: "pod stop -t 10", containerKind: "stop -t 0"}[t.Kind] // a tools member only sleeps
			if t.Running {
				err = errors.Join(err, podman(ctx, append(strings.Fields(how), t.Ref)...))
			}
		}
		return err
	})
}

func podman(ctx context.Context, args ...string) error {
	_, err := process.Combined(ctx, process.Call{Name: "podman " + strings.Join(args, " "), Prog: "podman", Args: args})
	return err
}

// drop removes one thing.
func drop(ctx context.Context, t Thing) error {
	how := map[string]string{podKind: "pod rm -f -t 10", containerKind: "rm -f -v -t 0", halfKind: "rm -f", volumeKind: "volume rm", networkKind: "network rm"}
	return podman(ctx, append(strings.Fields(how[t.Kind]), t.Ref)...)
}

// halves are the half-made containers of exactly the names that things have: the tools member's, and a pod's containers.
func halves(all, things []Thing) []Thing {
	var names []string
	for _, t := range things {
		names = append(names, t.Labels[nameLabel]+"-tools")
		if t.Kind == podKind {
			names = append(append(names, strings.Fields(t.Labels[containersLabel])...), fmt.Sprintf("%.12s-infra", t.Ref))
		}
	}
	return slices.DeleteFunc(slices.Clone(all), func(t Thing) bool { return t.Kind != halfKind || !slices.Contains(names, t.Name) })
}

// Remove removes all that the ended change owns, its data too. before names what the owner's folder made when there
// were no ids (System.Names), for its down alone: that goes too, if it has no id.
func Remove(ctx context.Context, held *change.Held, proof change.Ended, before []string, router Router) error {
	if err := proof.Of(held); err != nil {
		return err
	}
	// volumes and networks are read again once their users are gone, as podman removes some with a pod
	for _, kinds := range [][]string{{podKind, containerKind}, {volumeKind, networkKind}} {
		all, err := Inventory(ctx)
		if err != nil {
			return err
		}
		mine := slices.DeleteFunc(slices.Clone(all), func(t Thing) bool {
			return !slices.Contains(kinds, t.Kind) || t.ID() != held.ID && (t.ID() != "" || !slices.Contains(before, t.Kind+" "+t.Name))
		})
		for _, t := range append(halves(all, mine), mine...) {
			if name := t.Labels[nameLabel]; t.Kind == networkKind && name != "" {
				err = errors.Join(router.Remove(name, t.Name), machine.Default().Unplace(Work, name))
			}
			if err = errors.Join(err, drop(ctx, t)); err != nil {
				return err
			}
		}
	}
	return held.Forget()
}
