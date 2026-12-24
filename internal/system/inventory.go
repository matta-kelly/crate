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
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/process"
)

// The labels on all that a workspace makes: its folder, which is its change (a thing with none is no change's, whatever its
// name is), its name, what the thing was made from, a pod's containers by name, and the app that a pod is.
const folderLabel, nameLabel = "crate.folder", "crate.name"
const keyLabel, containersLabel, appLabel = "crate.key", "crate.containers", "crate.app"

// The kinds of a part. A half is a container that a killed podman left in its storage: it never ran, and has no label.
const podKind, containerKind, halfKind, volumeKind, networkKind, stepKind = "pod", "container", "half", "volume", "network", "step"

// Kinds are those a thing may have.
var Kinds = []string{podKind, containerKind, halfKind, volumeKind, networkKind}

// Thing is one thing podman keeps. A pod's containers are no things of their own.
type Thing struct {
	Kind, Name string
	Ref        string // what podman knows it by for good: its id, or a volume's name
	Labels     map[string]string
	Running    bool // something of it runs
	Whole      bool // all of it runs
}

// Folder is the change it belongs to, "" for none.
func (t Thing) Folder() string { return t.Labels[folderLabel] }

// Inventory is all that podman keeps on this machine, pods first. A list that fails, or is no list, fails the whole: half
// an answer reads as things that are gone.
func Inventory(ctx context.Context) ([]Thing, error) { return inventory(ctx) }

// inventory is Inventory, or what passes podman's filters. A filter is not only faster: podman gives the list of all pods to
// nobody while it stops one.
func inventory(ctx context.Context, filters ...string) ([]Thing, error) {
	ctx = process.EnsureBudget(ctx, limit.Busy())
	asks := [][]string{{podKind, "pod", "ps"}, {containerKind, "ps", "-a", "--external"}, {volumeKind, "volume", "ls"}, {networkKind, "network", "ls"}}
	lists, errs := make([][]Thing, len(asks)), make([]error, len(asks))
	var all sync.WaitGroup
	for i, ask := range asks {
		all.Go(func() { lists[i], errs[i] = list(ctx, ask[0], append(ask[1:], filters...)) })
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
func Of(things []Thing, folder string) []Thing {
	return slices.DeleteFunc(slices.Clone(things), func(t Thing) bool { return folder == "" || t.Folder() != folder })
}

// others are the things of a workspace's name that are not the change's: another change's by its label, or one with no
// label, by what crate called the network and the tools member. A network is in the way of no container.
func others(things []Thing, folder, name string) []Thing {
	return slices.DeleteFunc(slices.Clone(things), func(t Thing) bool {
		named := t.Labels[nameLabel] == name || t.Kind == networkKind && t.Name == name || t.Kind == containerKind && t.Name == name+"-tools"
		return !named || t.Folder() == folder
	})
}

// conflict says what has the name, to an owner whose folder asks for it too.
func conflict(name string, theirs []Thing) error {
	var has, hints []string
	for _, t := range theirs {
		of := "of the folder " + t.Folder()
		hint := fmt.Sprintf("the folder %s is not there. If it moved here, move it back to find its data again, or end that at once: crate down %[1]s", t.Folder())
		if t.Folder() == "" {
			of = "with no folder's label: from before crate gave one, or not crate's. Only you can end it, by hand"
		} else if there, err := change.There(t.Folder()); err == nil && !there && !slices.Contains(hints, hint) {
			hints = append(hints, hint)
		}
		has = append(has, fmt.Sprintf("  the %s %s, %s", t.Kind, t.Name, of))
	}
	return fmt.Errorf("conflict: %s is in use by what is not this folder's, and nothing of it was changed or removed:\n%s", name, strings.Join(append(has, hints...), "\n"))
}

// Read is what is known of the change now, with the things podman keeps.
func Read(things []Thing, folder string) change.Facts {
	f := change.Read(folder, NameOf(things, folder), slices.ContainsFunc(Of(things, folder), func(t Thing) bool { return t.Running }))
	f.Dead = gate(change.Note(folder, kindNote)) && len(change.Users(NameOf(things, folder))) == 0
	return f
}

// NameOf is the name of a change's workspace, by the first of its things.
func NameOf(things []Thing, folder string) string {
	for _, t := range Of(things, folder) {
		return t.Labels[nameLabel]
	}
	return ""
}

// Stop stops all that runs of the change held. Its data stays.
func Stop(ctx context.Context, held *change.Held, things []Thing) error {
	return held.While(networkKind, change.Note(held.Folder, networkKind), func() (err error) {
		for _, t := range Of(things, held.Folder) {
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
	if err := podman(ctx, out, args...); err != nil { // what a killed podman took half apart fails to go once
		return fmt.Errorf("the %s %s is still there: %w", t.Kind, t.Name, err)
	}
	return nil
}

// Remove removes all that the ended change owns, its data too, but the bases of a check whose folder is there.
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
	kept := "" // a check's bases, for the next one in its folder
	if there, err := change.There(held.Folder); err == nil && there && gate(change.Note(held.Folder, kindNote)) {
		kept = change.Note(held.Folder, setupName)
	}
	// its volumes are left, but those that podman removed with a pod
	all, err = list(ctx, volumeKind, []string{"volume", "ls", "--filter", "label=" + folderLabel + "=" + held.Folder})
	for _, t := range Of(all, held.Folder) {
		if !slices.Contains(strings.Fields(kept), t.Name) {
			err = errors.Join(err, drop(ctx, t, out))
		}
	}
	if err == nil {
		err = held.Forget()
	}
	if err == nil && kept != "" {
		err = held.SetNote(setupName, kept)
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
	mine, own := Of(all, held.Folder), len(others(all, held.Folder, held.Name)) == 0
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
		if router != nil {
			err = router.Remove(held.Name, held.Name)
		}
		err = errors.Join(err, machine.Default().StopSlice(cmp.Or(change.Note(held.Folder, kindNote), Work), held.Name),
			dropNoted(ctx, held, secretsNote, nil, out), dropNoted(ctx, held, imagesNote, nil, out), os.RemoveAll(fetchedDir(held.Name)))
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
	if err != nil {
		return err
	}
	dns := filepath.Join(strings.TrimSpace(root), "networks", "aardvark-dns")
	if err := os.Remove(filepath.Join(dns, held.Name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// podman's DNS server reads its files again when told, and ends when there are none. A podman that was killed can leave
	// it in an outside network that has ended, where nobody asks it: untold, it would be the server of each network from then on
	text, _ := os.ReadFile(filepath.Join(dns, "aardvark.pid"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(text)))
	if name, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); pid > 0 && string(name) == "aardvark-dns\n" {
		_ = syscall.Kill(pid, syscall.SIGHUP) // one that ended by itself since needs no word
	}
	return nil
}

// dropNoted removes the podman secrets that the change's plays made, or the images its check built, by the note that names
// them, but those in keep. They have no label.
func dropNoted(ctx context.Context, held *change.Held, note string, keep []string, out io.Writer) error {
	gone := slices.DeleteFunc(strings.Fields(change.Note(held.Folder, note)), func(name string) bool { return slices.Contains(keep, name) })
	if len(gone) == 0 {
		return nil
	}
	return podman(ctx, out, append(map[string][]string{secretsNote: {"secret", "rm", "--ignore"}, imagesNote: {"image", "rm", "--ignore"}}[note], gone...)...)
}
