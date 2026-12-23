package system

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/fault"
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

// Level makes the workspace what its folder asks for now, changes nothing that is so already, and never removes a volume.
// It gives the change held as a command's, so what the caller runs meets just that, and the caller releases it.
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
		if !alone {
			fmt.Fprintf(s.out(), "crate: %s changes, once no command runs in it\n", s.spec.Name)
		}
	}
}

// level compares each part with what is there, and says whether they are the same. With act it makes them the same,
// but after a podman that was killed or failed it only clears what that left, and the next look makes it all again.
func (s *System) level(ctx context.Context, home *change.Home, held *change.Held, act bool) (same bool, err error) {
	things, err := Inventory(ctx)
	if err != nil {
		return false, err
	}
	have := map[string]Thing{}
	for _, t := range things {
		have[t.Kind+" "+t.Name] = t
	}
	parts, err := s.parts(ctx, home)
	for _, p := range parts {
		if t, there := have[p.kind+" "+p.name]; there && t.ID() != home.ID {
			err = errors.Join(err, fmt.Errorf("conflict, so nothing is changed: the %s %s is of change %q, folder %q (none: from before there were ids), and crate down there ends it", p.kind, p.name, t.ID(), t.Labels[folderLabel]))
		}
	}
	whole := change.Note(home.ID, networkKind) != ""
	if err != nil || !whole && !act {
		return false, err
	}
	if !whole {
		return false, held.While(networkKind, "whole", func() error { return dropAll(ctx, owned(things, home.ID, nil), s.spec.Name, s.spec.Router) })
	}
	if act {
		_, err = s.place()
		if err = errors.Join(err, home.Keep(s.spec.Name)); err != nil {
			return false, err
		}
	}
	for _, t := range Of(things, home.ID) { // what the folder does not ask for now goes, but never its data
		if t.Kind != volumeKind && !slices.Contains(names(parts), t.Kind+" "+t.Name) {
			parts = append(parts, part{t.Kind, t.Name, "gone", "gone", func() error { return drop(ctx, t) }})
		}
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
			note, text = networkKind, "whole"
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
// and its setup, its apps, which run what setup made, and the routes to them.
func (s *System) parts(ctx context.Context, home *change.Home) (parts []part, err error) {
	decl, services, err := s.read()
	if err != nil {
		return nil, err
	}
	folders, err1 := decl.Tools.Folders()
	apps, err2 := s.shapes(decl)
	tools, err3 := s.toolsSpec(decl, folders)
	env, err4 := s.appEnv(apps)
	routerEnv, err5 := s.routerEnv(apps)
	// setup is made from the image, which holds the [dev] inputs (they name the lockfiles) as they are committed, and from
	// what the folder now holds of them that is not. The last path is no file: with no path at all, git gives all edits
	edits, err6 := change.Git(s.spec.Checkout, slices.Concat([]string{"diff", "--no-ext-diff", "--binary", "HEAD", "--"}, decl.Dev.Inputs, []string{".git/none"})...)
	setup := specKey([]string{s.setupKey(decl, folders), edits})
	if err := errors.Join(fault.Change(err1), err2, err3, err4, err5, err6); err != nil {
		return nil, err
	}
	ground := func(kind, name, undoes string, args ...string) {
		parts = append(parts, part{kind, name, "", undoes, func() error {
			return podman(ctx, slices.Concat([]string{kind, "create"}, args, s.labels(home, ""), []string{name})...)
		}})
	}
	pod := func(name, document, setup, aliases string) (key string) {
		args := []string{"--replace", "--network", s.spec.Name + ":alias=" + aliases}
		key = specKey(append(args, document, setup))
		labelled, bad := label(document, name, s.labels(home, key))
		err = errors.Join(err, bad)
		parts = append(parts, part{podKind, name, key, "ready " + name, func() error { return s.playDocument(ctx, labelled, args, s.placed) }})
		return key
	}
	step := func(name, key string, do func() error) { parts = append(parts, part{stepKind, name, key, "", do}) }
	ground(networkKind, s.spec.Name, "routes", "--opt", "isolate=strict")
	for _, v := range tools.Volumes {
		ground(volumeKind, v.Name, "setup")
	}
	for _, service := range services {
		for _, v := range volumesOf(service.Document) {
			if strings.HasPrefix(v, s.spec.Name+"-") { // any other belongs to the repo, and is no change's
				ground(volumeKind, v, "setup") // made here, since kube play takes one that is there, and labels none it makes
			}
		}
		pod(service.Name, service.Document, "", service.Alias)
	}
	tools.Network, tools.Env = s.spec.Name, append(tools.Env, env...)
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
	if len(routes) > 0 {
		step("routes", specKey([]string{fmt.Sprint(routes)}), func() error { return s.spec.Router.Add(s.spec.Name, s.spec.Name, routes) })
	}
	return parts, err
}

// Names is all that the folder's definition makes, as "<kind> <name>", as it was named before there were ids (Remove).
func (s *System) Names() ([]string, error) {
	parts, err := s.parts(context.Background(), &change.Home{})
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
