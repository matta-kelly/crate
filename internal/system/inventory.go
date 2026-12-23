package system

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
// name, its folder, that folder's own git directory, what the thing was made from, a pod's containers by name, and the app
// that a pod is.
const idLabel, nameLabel, folderLabel, adminLabel = "crate.id", "crate.name", "crate.folder", "crate.git"
const keyLabel, containersLabel, appLabel = "crate.key", "crate.containers", "crate.app"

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

// others are the things of a workspace's name that are not the change's: another change's by its label, or one from before
// there were ids, by what crate called the network and the tools member.
func others(things []Thing, id change.ID, name string) []Thing {
	return slices.DeleteFunc(slices.Clone(things), func(t Thing) bool {
		named := t.Labels[nameLabel] == name || t.Kind == networkKind && t.Name == name || t.Name == name+"-tools"
		return !named || t.Kind == halfKind || id != "" && t.ID() == id
	})
}

// conflict says what has the name, to an owner whose folder asks for it too.
func conflict(name string, theirs []Thing) error {
	var has []string
	for _, t := range theirs {
		of := fmt.Sprintf("of change %s, folder %s", t.ID(), t.Labels[folderLabel])
		if t.ID() == "" {
			of = "with no id: from before crate gave ids, or not crate's"
		}
		has = append(has, fmt.Sprintf("the %s %s, %s", t.Kind, t.Name, of))
	}
	return fmt.Errorf("conflict: %s is in use by what is not this folder's, and nothing of it was changed or removed:\n  %s\ncrate never takes these: end them from their own folder, or by hand if they have no id", name, strings.Join(has, "\n  "))
}

// Read is what is known of the change now, with the things podman keeps.
func Read(things []Thing, id change.ID) change.Facts {
	var folders, admins []string
	name, running := "", false
	for _, t := range Of(things, id) {
		folders, admins, running = append(folders, t.Labels[folderLabel]), append(admins, t.Labels[adminLabel]), running || t.Running
		name = t.Labels[nameLabel]
	}
	return change.Read(id, name, folders, admins, running)
}

// NameOf is the name of a change's workspace, by the first of its things.
func NameOf(things []Thing, id change.ID) string {
	for _, t := range Of(things, id) {
		return t.Labels[nameLabel]
	}
	return ""
}

// Stop stops all that runs of the change held. Its data stays.
func Stop(ctx context.Context, held *change.Held, things []Thing) error {
	return held.While(networkKind, change.Note(held.ID, networkKind), func() (err error) {
		for _, t := range Of(things, held.ID) {
			how := map[string]string{podKind: "pod stop -t 10", containerKind: "stop -t 0"}[t.Kind] // a tools member only sleeps
			if t.Running {
				err = errors.Join(err, podman(ctx, io.Discard, append(strings.Fields(how), t.Ref)...))
			}
		}
		return err
	})
}

// podman runs one podman, its output to out.
func podman(ctx context.Context, out io.Writer, args ...string) error {
	text, err := process.Combined(ctx, process.Call{Name: "podman " + strings.Join(args, " "), Prog: "podman", Args: args})
	if text != "" {
		fmt.Fprintln(out, text)
	}
	return err
}

// drop removes one thing.
func drop(ctx context.Context, t Thing, out io.Writer) error {
	how := map[string]string{podKind: "pod rm -f -t 10", containerKind: "rm -f -v -t 0", halfKind: "rm -f", volumeKind: "volume rm", networkKind: "network rm"}
	args := append(strings.Fields(how[t.Kind]), t.Ref)
	if t.Labels[appLabel] != "" { // a dev server has nothing to end well, and may not hear that it should
		args = []string{"pod", "rm", "-f", "-t", "0", t.Ref}
	}
	if podman(ctx, out, args...) == nil {
		return nil
	}
	return podman(ctx, out, args...) // what a killed podman took half apart fails to go once
}

// Remove removes all that the ended change owns, its data too.
func Remove(ctx context.Context, held *change.Held, proof change.Ended, router Router, out io.Writer) error {
	if err := proof.Of(held); err != nil {
		return err
	}
	all, err := Inventory(ctx)
	if err != nil {
		return err
	}
	if err := held.While(networkKind, "", func() error { return dropAll(ctx, held, all, router, out) }); err != nil {
		return err
	}
	all, err = Inventory(ctx) // again, as podman removes some volumes with a pod
	for _, t := range Of(all, held.ID) {
		err = errors.Join(err, drop(ctx, t, out))
	}
	if err == nil {
		err = held.Forget()
	}
	return err
}

// dropAll drops all of a workspace but its data. Its network and podman's DNS file of that are one thing here: a podman
// that is killed can leave the file when the network goes, and in any later network with the same addresses it answers
// with a dead one. Its volumes go after this (Remove), so a change whose file is still there is found again.
//
// What has no label is the change's by its name alone: a half-made container, the slice, the routes, the DNS file, the
// fetched folder and the secrets. So none of that goes while a thing that is not the change's has the name.
func dropAll(ctx context.Context, held *change.Held, all []Thing, router Router, out io.Writer) (err error) {
	mine, own := Of(all, held.ID), len(others(all, held.ID, held.Name)) == 0
	if own {
		halves := []string{held.Name + "-tools"}
		for _, t := range mine {
			if t.Kind == podKind {
				halves = append(append(halves, strings.Fields(t.Labels[containersLabel])...), fmt.Sprintf("%.12s-infra", t.Ref))
			}
		}
		for _, t := range all {
			if t.Kind == halfKind && slices.Contains(halves, t.Name) {
				err = errors.Join(err, drop(ctx, t, out))
			}
		}
	}
	for _, t := range mine {
		if t.Kind != volumeKind && t.Kind != networkKind {
			err = errors.Join(err, drop(ctx, t, out))
		}
	}
	if err != nil {
		return err
	}
	if own { // the slice stops first: in it, the netavark of a podman that was killed may still write the file
		kind := map[bool]string{false: Work, true: Attempt}[change.Note(held.ID, attemptNote) != ""]
		err = errors.Join(router.Remove(held.Name, held.Name), machine.Default().Unplace(kind, held.Name),
			dropSecrets(ctx, held, nil, out), os.RemoveAll(fetchedDir(held.Name)))
	}
	for _, t := range mine {
		if t.Kind == networkKind {
			err = errors.Join(err, drop(ctx, t, out))
		}
	}
	if err != nil || !own {
		return err
	}
	if _, there := lookup(ctx, "network", "exists", held.Name); process.ExitCode(there) != 1 {
		return there // a network that is there keeps its file
	}
	root, err := lookup(ctx, "info", "--format", "{{.Store.RunRoot}}")
	if err == nil {
		err = os.Remove(filepath.Join(strings.TrimSpace(root), "networks", "aardvark-dns", held.Name))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// dropSecrets removes the podman secrets that the change's plays made, by its note, but those in keep. They have no label.
func dropSecrets(ctx context.Context, held *change.Held, keep []string, out io.Writer) error {
	gone := slices.DeleteFunc(strings.Fields(change.Note(held.ID, secretsNote)), func(name string) bool { return slices.Contains(keep, name) })
	if len(gone) == 0 {
		return nil
	}
	return podman(ctx, out, append([]string{"secret", "rm", "--ignore"}, gone...)...)
}
