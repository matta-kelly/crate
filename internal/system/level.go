package system

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/router"
	"go.yaml.in/yaml/v3"
)

// part is one thing or one step of a workspace as its folder asks for it. A step is no thing of podman's: it is done when
// the note of its name holds its key.
type part struct {
	kind, name string
	key        string // changes with all it is made from
	undoes     string // the step that is to do again once this thing is made or started
	make       func() error
}

// Level makes the workspace what its folder asks for now, and changes nothing that is so already. It gives the change
// held as a command's, so what the caller runs meets just that, and the caller releases it. It never removes a volume,
// and a step that fails is left as it is: the next Level goes on from there.
func (s *System) Level(ctx context.Context, home *change.Home) (*change.Held, error) {
	ctx = s.keepBudget(ctx)
	s.resolveEngine(ctx)
	s.spec.Name = cmp.Or(home.Name, s.spec.Name) // a folder that moved keeps the name it began with
	err := s.Image(ctx)
	if err == nil && home.ID == "" {
		err = home.Keep("")
	}
	if err != nil {
		return nil, err
	}
	for alone := false; ; alone = true {
		held, err := change.Hold(ctx, home.ID, alone)
		if err != nil {
			return nil, err
		}
		same, err := s.level(ctx, home, held, alone)
		if same {
			return held, held.Share()
		}
		held.Release()
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(s.out(), "crate: %s changes, once no command runs in it\n", s.spec.Name)
	}
}

// level compares each part with what is there, and says whether they are the same. With act it makes them the same.
func (s *System) level(ctx context.Context, home *change.Home, held *change.Held, act bool) (same bool, err error) {
	things, err := Inventory(ctx)
	if err != nil {
		return false, err
	}
	have := map[string]Thing{}
	for _, t := range things {
		have[t.Kind+" "+t.Name] = t
	}
	network := change.Note(home.ID, networkKind)
	if have[networkKind+" "+network].ID() != home.ID {
		network = s.spec.Name + "-" + strings.ToLower(rand.Text()[:8])
	}
	parts, err := s.parts(ctx, home, network, things)
	for _, p := range parts {
		if t, there := have[p.kind+" "+p.name]; there && t.ID() != home.ID {
			err = errors.Join(err, fmt.Errorf("conflict, so nothing is changed: the %s %s is of change %q, folder %q (none: from before there were ids), and crate down there ends it", p.kind, p.name, t.ID(), t.Labels[folderLabel]))
		}
	}
	if act && err == nil {
		_, err = s.place()
		err = errors.Join(err, home.Keep(s.spec.Name))
		mine := Of(things, home.ID)
		for _, t := range append(halves(things, mine), mine...) { // what the folder does not ask for now, but never its data
			if t.Kind != volumeKind && t.Kind != networkKind && !slices.Contains(names(parts), t.Kind+" "+t.Name) {
				err = errors.Join(err, held.While(networkKind, network, func() error { return drop(ctx, t) }))
			}
		}
	}
	if err != nil {
		return false, err
	}
	for _, p := range parts {
		t, there := have[p.kind+" "+p.name]
		same := there && t.Labels[keyLabel] == p.key
		if same && t.Whole || p.kind == stepKind && change.Note(home.ID, p.name) == p.key {
			continue
		}
		if !act {
			return false, nil
		}
		do := p.make
		switch {
		case same && p.kind == podKind:
			do = func() error { return s.startPod(ctx, t.Ref, s.placed) }
		case same:
			do = func() error { return podman(ctx, "start", t.Ref) }
		case there && p.kind == containerKind: // run's own --replace would leave the volumes of its image
			do = func() error { return errors.Join(drop(ctx, t), p.make()) }
		}
		note, text := p.name, p.key
		if p.kind != stepKind {
			// podman keeps one DNS file for a network's name, and a podman that is killed can leave it wrong for good. So with
			// no note of its network, the change gets one with a new name, and every member is made again on that
			note, text = networkKind, network
			if err := held.SetNote(p.undoes, ""); err != nil {
				return false, err
			}
		}
		if err := held.While(note, text, do); err != nil {
			return false, err
		}
	}
	return true, nil
}

// parts is all the workspace is made of, in the order it is made: its network and volumes, its services, its tools member
// and its setup, its apps, which run what setup made, and the routes to them. things is what is there now.
func (s *System) parts(ctx context.Context, home *change.Home, network string, things []Thing) (parts []part, err error) {
	decl, services, err := s.read()
	if err != nil {
		return nil, err
	}
	folders, err1 := decl.Tools.Folders()
	err1 = fault.Change(err1)
	apps, err2 := s.shapes(decl)
	tools, err3 := s.toolsSpec(decl, folders)
	env, err4 := s.appEnv(apps)
	routerEnv, err5 := s.routerEnv(apps)
	setup, err6 := s.madeFrom(s.setupKey(decl, folders), decl.Dev.Inputs)
	if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
		return nil, err
	}

	ground := func(kind, name string, args ...string) {
		parts = append(parts, part{kind, name, "", "setup", func() error {
			return podman(ctx, slices.Concat([]string{kind, "create"}, args, s.labels(home, ""), []string{name})...)
		}})
	}
	pod := func(name, document, setup, aliases string) (key string) {
		args := []string{"--replace", "--network", network + ":alias=" + aliases}
		key = specKey(append(args, document, setup))
		labelled, bad := label(document, name, s.labels(home, key))
		err = errors.Join(err, bad)
		parts = append(parts, part{podKind, name, key, "ready " + name, func() error { return s.playDocument(ctx, labelled, args, s.placed) }})
		return key
	}
	step := func(name, key string, do func() error) {
		parts = append(parts, part{stepKind, name, key, "", do})
	}

	ground(networkKind, network, "--opt", "isolate=strict")
	for _, v := range tools.Volumes {
		ground(volumeKind, v.Name)
	}
	for _, service := range services {
		for _, v := range volumesOf(service.Document) {
			if strings.HasPrefix(v, s.spec.Name+"-") { // any other belongs to the repo, and is no change's
				ground(volumeKind, v) // made here, since kube play takes one that is there, and labels none it makes
			}
		}
		pod(service.Name, service.Document, "", service.Alias)
	}
	tools.Network, tools.Env = network, append(tools.Env, env...)
	key := specKey(s.runArgs(tools))
	tools.Labels = s.labels(home, key)
	parts = append(parts, part{containerKind, tools.Name, key, "setup", func() error {
		tools.Placement = s.placed
		_, err := s.call(ctx, s.runArgs(tools)...)
		return err
	}})
	if decl.Tools.Setup != "" {
		step("setup", setup, func() error { return s.setup(ctx, decl.Tools.Setup) })
	}
	var routes []router.Route
	for _, sh := range apps {
		if !s.runs(sh.app) {
			continue
		}
		r, err := s.shape(sh.app, "", s.dev(sh.app, folders, routerEnv))
		if err != nil {
			return nil, fault.Change(err)
		}
		key := pod(r.Pod, r.Document, setup, sh.app.Name+",alias="+r.Pod)
		if r.Health {
			step("ready "+r.Pod, key, func() error { return s.ready(ctx, r.Container) })
		}
		for _, p := range r.Ports {
			routes = append(routes, router.Route{Name: p.Name, Target: r.Pod, Port: p.Port})
		}
	}
	step("routes", specKey(append(names(parts), fmt.Sprint(routes))), func() (err error) {
		for _, t := range Of(things, home.ID) { // nothing of the workspace is on another network now, so those go
			if t.Kind == networkKind && t.Name != network {
				err = errors.Join(err, s.spec.Router.Remove(s.spec.Name, t.Name), drop(ctx, t))
			}
		}
		if err != nil || len(routes) == 0 {
			return err
		}
		return s.spec.Router.Add(s.spec.Name, network, routes)
	})
	return parts, err
}

// Names is all that the folder's definition makes, as "<kind> <name>", as it was named before there were ids (Remove).
func (s *System) Names() ([]string, error) {
	parts, err := s.parts(context.Background(), &change.Home{}, s.spec.Name, nil)
	return names(parts), err
}

func names(parts []part) (names []string) {
	for _, p := range parts {
		names = append(names, p.kind+" "+p.name)
	}
	return names
}

// labels are those of a thing of the workspace, made from key, as podman's flags.
func (s *System) labels(home *change.Home, key string) []string {
	return []string{"--label=" + idLabel + "=" + string(home.ID), "--label=" + nameLabel + "=" + s.spec.Name, "--label=" + keyLabel + "=" + key,
		"--label=" + folderLabel + "=" + home.Folder, "--label=" + adminLabel + "=" + home.Admin}
}

// label puts the labels, and one with its containers' names, on a document's Pod, which is the first of it.
func label(document, name string, labels []string) (string, error) {
	documents := splitDocuments(document)
	var pod yaml.Node
	if err := yaml.Unmarshal([]byte(documents[0]), &pod); err != nil {
		return "", err
	}
	containers := "--label=" + containersLabel + "="
	for _, c := range field(field(documentRoot(&pod), "spec"), "containers").Content {
		containers += name + "-" + scalar(c, "name") + " "
	}
	at := ensureMap(ensureMap(documentRoot(&pod), "metadata"), "labels")
	for _, l := range append(labels, containers) {
		key, value, _ := strings.Cut(strings.TrimPrefix(l, "--label="), "=")
		setField(at, key, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
	}
	first, err := yaml.Marshal(&pod)
	documents[0] = string(first)
	return strings.Join(documents, "\n---\n"), err
}

// madeFrom is the key of what setup makes: base, which holds the image and so the [dev] inputs as they are committed,
// and what the folder now holds of those inputs (they name the lockfiles) that is not.
func (s *System) madeFrom(base string, inputs []string) (string, error) {
	if len(inputs) == 0 {
		return base, nil
	}
	edits, err := process.Output(context.Background(), process.Call{Name: "git diff", Prog: "git", Limit: limit.Git(),
		Args: append([]string{"-C", s.spec.Checkout, "--no-optional-locks", "diff", "--no-ext-diff", "--binary", "HEAD", "--"}, inputs...)})
	return specKey([]string{base, edits}), err
}
