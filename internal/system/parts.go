package system

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/router"
	"go.yaml.in/yaml/v3"
)

// part is one thing or one step of a workspace as its folder asks for it. A step is no thing of podman's: it is done when
// the note of its name holds its key.
type part struct {
	kind, name string
	key        string // changes with all it is made from
	undoes     string // the step that is to do again once this thing is made or started
	step, app  string // the step of the record it belongs to, "" for none, and the app that step is of
	make       func() error
}

// parts is all the workspace is made of, in the order it is made: its network, its services, its tools member and its
// setup, its apps, which run what setup made, and the routes to them. secrets are podman's, which the apps' plays make.
func (s *System) parts(ctx context.Context, passed string) (parts []part, secrets []string, err error) {
	decl, services, err := s.read()
	if err != nil {
		return nil, nil, err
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
	mounted, err7 := s.mounted()
	if err := errors.Join(fault.Change(err1), err2, err3, err4, err5, err6, err7); err != nil {
		return nil, nil, err
	}
	// a workspace's setup is done again once something it may have written to is new. A check's is done by its bases alone
	undoes, bases, fills := setupName, "", false
	if gate(s.spec.Kind) {
		undoes, bases = "", s.bases(decl, setup, tools.Volumes)
		fills = !strings.HasPrefix(s.kept, each)
	}
	when, names := "", strings.Fields(passed) // when names were passed, then each
	if len(names) > 0 {
		when, names = names[0], names[1:]
	}
	again := cmp.Or(s.again, change.Note(s.spec.Checkout, againNote))
	at, app := "", "" // the step of the record that what is added now belongs to
	add := func(kind, name, key, undoes string, do func() error) {
		parts = append(parts, part{kind, name, key, undoes, at, app, do})
	}
	ground := func(kind, name, undoes string, args ...string) {
		key := strings.Join(args, " ")
		add(kind, name, key, undoes, func() error {
			_, err := s.call(ctx, slices.Concat([]string{kind, "create"}, args, s.labels(key), []string{name})...)
			return err
		})
	}
	// pod is a document's Pod: keyed is what its key is made from, and document gives what is played
	pod := func(name, keyed, aliases, also string, document func() (string, error)) (key string) {
		args, of := []string{"--replace", "--network", s.spec.Name + ":alias=" + aliases}, app
		if gate(s.spec.Kind) {
			args = args[1:] // it starts with no pod
		}
		key = specKey(append(args, keyed, also))
		add(podKind, name, key, "ready "+name, func() error {
			text, err := document()
			if err == nil {
				text, err = label(text, name, append(s.labels(key), "--label="+appLabel+"="+of))
			}
			if err != nil {
				return err
			}
			return s.playDocument(ctx, text, args, s.placed)
		})
		return key
	}
	if len(services) > 0 {
		at = record.Services
	}
	network := []string{"--opt", "isolate=strict"}
	if s.spec.Kind == Attempt {
		network = append(network, "--internal") // it has no way out
	}
	ground(networkKind, s.spec.Name, "routes", network...)
	for _, service := range services {
		for _, v := range emptyDirs(service.Document) {
			ground(volumeKind, v, undoes) // made here, since kube play takes one that is there, and labels none it makes
		}
		pod(service.Name, service.Document, service.Alias, again, func() (string, error) { return service.Document, nil })
	}
	at = record.Tools
	if fills {
		at = record.Setup
	}
	for i, v := range tools.Volumes {
		ground(volumeKind, v.Name, map[bool]string{false: undoes, true: setupName}[fills])
		tools.Volumes[i].Overlay = fills
	}
	if fills {
		add(stepKind, setupName, bases, "", func() error { return s.prime(ctx, decl, folders) })
	}
	at = record.Tools
	tools.Network, tools.Env = s.spec.Name, append(tools.Env, env...)
	key := specKey(append(s.runArgs(tools), mounted))
	tools.Labels = s.labels(key)
	add(containerKind, tools.Name, key, undoes, func() error {
		tools.Placement = s.placed
		_, err := s.call(ctx, s.runArgs(tools)...)
		return err
	})
	if at = record.Setup; decl.Tools.Setup != "" && !fills {
		name := map[bool]string{false: setupName, true: "setup of this run"}[gate(s.spec.Kind)]
		add(stepKind, name, setup, "", func() error { return s.setup(ctx, decl.Tools.Setup) })
	}
	var routes []router.Route
	for _, sh := range apps {
		if !s.runs(sh.app) {
			continue
		}
		at, app = "", "" // a build has a step of its own
		shape := func(value func(string) string) (Render, error) {
			return s.shape(sh.app, "", s.dev(sh.app, folders, routerEnv, names, value))
		}
		if gate(s.spec.Kind) {
			add(stepKind, "build "+sh.app.Name, "built", "", func() error { return s.build(ctx, sh) })
			shape = func(func(string) string) (Render, error) {
				return s.shape(sh.app, "localhost/"+s.appPod(sh.app.Name), nil)
			}
		}
		at, app = record.App, sh.app.Name
		// a name's value is in no key, as a key is a label: when it was passed stands for it
		r, err := shape(func(string) string { return when })
		if err != nil {
			return nil, nil, fault.Change(err)
		}
		secrets = append(secrets, r.Secrets...)
		for _, v := range slices.Concat(emptyDirs(r.Document), r.Files) {
			ground(volumeKind, v, "")
		}
		key := pod(r.Pod, r.Document, app+",alias="+r.Pod, setup+mounted, func() (string, error) {
			for _, name := range names {
				if _, there := os.LookupEnv(name); !there {
					return "", fmt.Errorf("app %s is to be made again, and up -e gave it %s, whose value crate keeps nowhere: run crate up with each -e again", sh.app.Name, name)
				}
			}
			r, err := shape(os.Getenv)
			return r.Document, err
		})
		if r.Health {
			add(stepKind, "ready "+r.Pod, key, "", func() error { return s.ready(ctx, r.Container) })
		}
		for _, p := range r.Ports {
			routes = append(routes, router.Route{Name: p.Name, Target: r.Pod, Port: p.Port})
		}
	}
	if at, app = "", ""; s.spec.Kind == Work {
		add(stepKind, "routes", specKey([]string{fmt.Sprint(routes)}), "", func() error {
			if len(routes) == 0 {
				return s.spec.Router.Remove(s.spec.Name, s.spec.Name)
			}
			if err := s.spec.Router.Add(s.spec.Name, s.spec.Name, routes); err != nil {
				return fmt.Errorf("app: its routes: %w", err)
			}
			return nil
		})
	}
	return parts, secrets, nil
}

// mounted is what the disk knows the mounted folders by. A container that runs keeps the folder it began with, though that was
// deleted and another is at its path now, so it is made again for that one.
func (s *System) mounted() (which string, err error) {
	for _, m := range append([]Mount{{Path: s.spec.Checkout}}, s.spec.Mounts...) {
		info, err := os.Stat(m.Path)
		if err != nil {
			return "", err
		}
		which += fmt.Sprint(info.Sys().(*syscall.Stat_t).Ino, " ")
	}
	return which, nil
}

// labels are those of a thing of the workspace, made from key, as podman's flags.
func (s *System) labels(key string) []string {
	return []string{"--label=" + folderLabel + "=" + s.spec.Checkout, "--label=" + nameLabel + "=" + s.spec.Name, "--label=" + keyLabel + "=" + key}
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

// emptyDirs are the names of the volumes that podman makes for a document's emptyDirs, but those in memory.
func emptyDirs(document string) (names []string) {
	var pod struct {
		Spec struct {
			Volumes []struct {
				Name     string            `yaml:"name"`
				EmptyDir map[string]string `yaml:"emptyDir"`
			} `yaml:"volumes"`
		} `yaml:"spec"`
	}
	_ = yaml.Unmarshal([]byte(document), &pod) // its first document, which was read before
	for _, v := range pod.Spec.Volumes {
		if v.EmptyDir != nil && v.EmptyDir["medium"] != "Memory" {
			names = append(names, v.Name)
		}
	}
	return names
}
