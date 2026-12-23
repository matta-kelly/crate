package system

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/process"
)

// The labels on all that a workspace makes: its change's id (a thing with none is no change's, whatever its name is), its
// name, its folder, that folder's own git directory, what the thing was made from, and a pod's containers by name.
const idLabel, nameLabel, folderLabel, adminLabel = "crate.id", "crate.name", "crate.folder", "crate.git"
const keyLabel, containersLabel = "crate.key", "crate.containers"

// The kinds of a part. A half is a container that a killed podman left in its storage: it never ran, and has no label.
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
		runs := r.State == "running" || r.Status == "Running" // a container's state, a pod's status
		half := r.State == "storage"
		t := Thing{Kind: map[bool]string{false: kind, true: halfKind}[half], Name: cmp.Or(r.Name, strings.Join(r.Names, ",")), Ref: cmp.Or(r.ID, r.Name), Labels: r.Labels,
			Running: runs || r.Status == "Degraded", Whole: runs || kind == volumeKind || kind == networkKind}
		if r.Pod == "" || half {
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
	running := false
	for _, t := range Of(things, id) {
		folders, admins, running = append(folders, t.Labels[folderLabel]), append(admins, t.Labels[adminLabel]), running || t.Running
	}
	return change.Read(id, folders, admins, running)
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
	args := append(strings.Fields(how[t.Kind]), t.Ref)
	if podman(ctx, args...) == nil {
		return nil
	}
	return podman(ctx, args...) // what a killed podman took half apart fails to go once
}

// Remove removes all that the ended change owns, its data too. before names what the owner's folder made when there
// were no ids (System.Names), for its down alone: that goes too, if it has no id.
func Remove(ctx context.Context, held *change.Held, proof change.Ended, before []string, router Router) error {
	if err := proof.Of(held); err != nil {
		return err
	}
	all, err := Inventory(ctx)
	if err != nil {
		return err
	}
	mine, name := owned(all, held.ID, before), ""
	for _, t := range mine {
		name = cmp.Or(name, t.Labels[nameLabel], map[string]string{networkKind: t.Name}[t.Kind])
	}
	if err := held.While(networkKind, "", func() error { return dropAll(ctx, mine, name, router) }); err != nil {
		return err
	}
	all, err = Inventory(ctx) // again, as podman removes some volumes with a pod
	for _, t := range owned(all, held.ID, before) {
		err = errors.Join(err, drop(ctx, t))
	}
	if err == nil {
		err = held.Forget()
	}
	return err
}

// owned are the things of a change, and those with no id that before names. First come the half-made containers of exactly
// the names that those have: the tools member's, and a pod's containers.
func owned(all []Thing, id change.ID, before []string) []Thing {
	mine := slices.DeleteFunc(slices.Clone(all), func(t Thing) bool {
		return t.ID() != id && (t.ID() != "" || !slices.Contains(before, t.Kind+" "+t.Name))
	})
	var names []string
	for _, t := range mine {
		names = append(names, t.Labels[nameLabel]+"-tools")
		if t.Kind == podKind {
			names = append(append(names, strings.Fields(t.Labels[containersLabel])...), fmt.Sprintf("%.12s-infra", t.Ref))
		}
	}
	return append(slices.DeleteFunc(slices.Clone(all), func(t Thing) bool { return t.Kind != halfKind || !slices.Contains(names, t.Name) }), mine...)
}

// dropAll drops all of a workspace but its data. Its network and podman's DNS file of that are one thing here: a podman
// that is killed can leave the file when the network goes, and in any later network with the same addresses it answers
// with a dead one. Its volumes go after this (Remove), so a change whose file is still there is found again.
func dropAll(ctx context.Context, things []Thing, name string, router Router) (err error) {
	for _, t := range things {
		if t.Kind != volumeKind && t.Kind != networkKind {
			err = errors.Join(err, drop(ctx, t))
		}
	}
	if err != nil || name == "" {
		return err
	}
	// the slice stops first: in it, the netavark of a podman that was killed may still write the file
	err = errors.Join(router.Remove(name, name), machine.Default().Unplace(Work, name))
	for _, t := range things {
		if t.Kind == networkKind {
			err = errors.Join(err, drop(ctx, t))
		}
	}
	if _, there := lookup(ctx, "network", "exists", name); err != nil || process.ExitCode(there) != 1 {
		return errors.Join(err, there) // a network that is there keeps its file
	}
	root, err := lookup(ctx, "info", "--format", "{{.Store.RunRoot}}")
	if err == nil {
		err = os.Remove(filepath.Join(strings.TrimSpace(root), "networks", "aardvark-dns", name))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
