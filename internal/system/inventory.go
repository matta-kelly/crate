package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/process"
)

// The labels on everything a workspace makes. What does not carry the id is not a change's, whatever its name is.
const (
	idLabel     = "crate.id"
	folderLabel = "crate.folder"
	repoLabel   = "crate.repo"
	keyLabel    = "crate.key" // the key of the definition it was made from
)

// The kinds of a thing podman keeps, in the order they are removed: each only once nothing uses it.
const (
	podKind       = "pod"
	containerKind = "container"
	volumeKind    = "volume"
	networkKind   = "network"
)

var kinds = []string{podKind, containerKind, volumeKind, networkKind}

// Thing is one thing podman keeps.
type Thing struct {
	Kind    string
	Name    string
	Ref     string // what podman knows it by for good: its id, or a volume's name
	Labels  map[string]string
	Running bool
	Whole   bool // everything of it runs, a pod's containers too
	Started time.Time
	Members []string // a pod's containers
	Pod     bool     // a container of a pod, which goes with it
}

// ID is the change it belongs to, "" for none.
func (t Thing) ID() change.ID { return change.ID(t.Labels[idLabel]) }

// Repo is the git directory its change's worktree list is in.
func (t Thing) Repo() string { return t.Labels[repoLabel] }

// Folder is the checkout it was made for.
func (t Thing) Folder() string { return t.Labels[folderLabel] }

// Inventory is all that podman keeps on this machine, in the order of kinds. One list that fails, or gives no list,
// fails the whole: half an answer reads as things that are gone.
func Inventory(ctx context.Context) ([]Thing, error) {
	ctx = process.EnsureBudget(ctx, limit.Busy())
	type answer struct {
		things []Thing
		err    error
	}
	asks := map[string]func() ([]Thing, error){
		podKind:       func() ([]Thing, error) { return list(ctx, podThing, "pod", "ps", "--format", "json") },
		containerKind: func() ([]Thing, error) { return list(ctx, containerThing, "ps", "-a", "--format", "json") },
		volumeKind:    func() ([]Thing, error) { return list(ctx, volumeThing, "volume", "ls", "--format", "json") },
		networkKind:   func() ([]Thing, error) { return list(ctx, networkThing, "network", "ls", "--format", "json") },
	}
	answers := map[string]chan answer{}
	for kind, ask := range asks {
		c := make(chan answer, 1)
		answers[kind] = c
		go func() {
			things, err := ask()
			c <- answer{things, err}
		}()
	}
	var all []Thing
	var failed error
	for _, kind := range kinds {
		a := <-answers[kind]
		failed = errors.Join(failed, a.err)
		all = append(all, a.things...)
	}
	if failed != nil {
		return nil, fmt.Errorf("what podman keeps is not known: %w", failed)
	}
	return all, nil
}

// row is the part of podman's lists that crate reads. A network's keys are in lower case, which Go's json takes too.
type row struct {
	ID         string
	Name       string
	Names      json.RawMessage
	Labels     map[string]string
	State      string
	Status     string
	StartedAt  int64
	Pod        string
	Containers []struct{ Names, Status string }
}

func list(ctx context.Context, make func(row) Thing, args ...string) ([]Thing, error) {
	out, err := lookup(ctx, args...)
	if err != nil {
		return nil, err
	}
	var rows []row
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("podman %s gave no list: %w", strings.Join(args, " "), err)
	}
	if rows == nil {
		return nil, fmt.Errorf("podman %s gave no list: %q", strings.Join(args, " "), out)
	}
	things := []Thing{}
	for _, r := range rows {
		things = append(things, make(r))
	}
	return things, nil
}

func podThing(r row) Thing {
	t := Thing{Kind: podKind, Name: r.Name, Ref: r.ID, Labels: r.Labels, Whole: r.Status == "Running"}
	for _, c := range r.Containers {
		t.Members = append(t.Members, c.Names)
		t.Running = t.Running || c.Status == "running"
	}
	return t
}

func containerThing(r row) Thing {
	var names []string
	_ = json.Unmarshal(r.Names, &names)
	return Thing{Kind: containerKind, Name: strings.Join(names, ","), Ref: r.ID, Labels: r.Labels, Pod: r.Pod != "",
		Running: r.State == "running", Whole: r.State == "running", Started: time.Unix(r.StartedAt, 0)}
}

func volumeThing(r row) Thing {
	return Thing{Kind: volumeKind, Name: r.Name, Ref: r.Name, Labels: r.Labels}
}

func networkThing(r row) Thing {
	return Thing{Kind: networkKind, Name: r.Name, Ref: r.ID, Labels: r.Labels}
}

// Of is the things of one change.
func Of(things []Thing, id change.ID) []Thing {
	var out []Thing
	for _, t := range things {
		if id != "" && t.ID() == id {
			out = append(out, t)
		}
	}
	return out
}

// Stop stops all that runs of the change that held is of. Its data stays.
func Stop(ctx context.Context, held *change.Held, things []Thing) error {
	for _, t := range Of(things, held.ID) {
		if !t.Running || t.Pod {
			continue
		}
		args := []string{"stop", "-t", "0", t.Ref} // the tools member only sleeps, and hears no TERM
		if t.Kind == podKind {
			args = []string{"pod", "stop", "-t", "10", t.Ref}
		}
		if _, err := process.Combined(ctx, process.Call{Name: "podman stop " + t.Name, Prog: "podman", Args: args}); err != nil {
			return err
		}
	}
	return nil
}

// Remove removes all that carries the id the proof is for, and nothing else: what it removes is chosen by the proof. The
// caller holds that change, alone.
func Remove(ctx context.Context, held *change.Held, proof change.Ended, router Router) ([]Thing, error) {
	id, _, err := proof.For()
	if err != nil {
		return nil, err
	}
	if held.ID != id {
		return nil, fmt.Errorf("the proof is for %s, and the lock for %s", id, held.ID)
	}
	all, err := Inventory(ctx)
	if err != nil {
		return nil, err
	}
	var removed []Thing
	for _, t := range Of(all, id) {
		if t.Kind == containerKind && t.Pod {
			continue
		}
		args := map[string][]string{
			podKind:       {"pod", "rm", "-f", "-t", "10", t.Ref},
			containerKind: {"rm", "-f", "-v", "-t", "0", t.Ref},
			volumeKind:    {"volume", "rm", t.Ref},
			networkKind:   {"network", "rm", t.Ref},
		}[t.Kind]
		if t.Kind == networkKind && router != nil {
			if err := router.Remove(t.Name, t.Name); err != nil {
				return removed, err
			}
		}
		if _, err := process.Combined(ctx, process.Call{Name: "podman " + t.Kind + " rm " + t.Name, Prog: "podman", Args: args}); err != nil {
			return removed, err
		}
		if t.Kind == networkKind {
			if err := machine.Default().Unplace(Work, t.Name); err != nil {
				return removed, err
			}
		}
		removed = append(removed, t)
	}
	return removed, held.Forget()
}

// owned are the labels of a thing of the workspace, made from key.
func (s *System) owned(key string) map[string]string {
	return map[string]string{idLabel: string(s.spec.Home.ID), folderLabel: s.spec.Home.Folder, repoLabel: s.spec.Home.Repo, keyLabel: key}
}

// labelFlags are labels as podman's flags, in order.
func labelFlags(labels map[string]string) []string {
	var flags []string
	for name, value := range labels {
		flags = append(flags, "--label="+name+"="+value)
	}
	slices.Sort(flags)
	return flags
}
