package system

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/member"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/router"
	"go.yaml.in/yaml/v3"
)

// part is one thing or one step of a workspace as its folder asks for it. A step is no thing of podman's: it is done when
// the note of its name holds its key.
type part struct {
	kind, name string
	key        string // changes with all it is made from
	code       string // of an app: what the folder holds now of its code. It is only started again for another
	undoes     string // the step that is to do again once this thing is made or started
	make       func(context.Context) error
	step, app  string // the step of the record it belongs to, "" for none, and the app that step is of (in)
}

// waits says that a step only waits for a pod to be ready.
func (p part) waits() bool { return p.kind == stepKind && strings.HasPrefix(p.name, "ready ") }

// plan is all that a workspace is made of, in the order it is made.
type plan struct {
	parts   []part
	secrets []string // podman's, which the apps' plays make
	bases   bases    // of a check
}

// source is what the parts are made from, read once.
type source struct {
	decl     declaration.Declaration
	services []Service
	folders  []string // of the tools volumes
	apps     []shaped
	tools    member.Spec
	router   string            // the env of an app that is the router's URL (routerEnv)
	setup    string            // the key of what setup is made from
	mounted  string            // what the disk knows the mounted folders by
	files    map[string]string // what the folder holds of the apps' inputs (change.Files), of a workspace
	asked    asked
}

// plan is the parts of the workspace: its network, its services, its tools member and its setup, its apps, which run what
// setup made, and the routes to them. A check's setup that fills bases comes before the services: what it would put in one
// goes with the check, and the bases stay, so it is to fail with none there (check.go).
func (s *System) plan(ctx context.Context, now asked) (p plan, err error) {
	src, err := s.source(ctx, now)
	if err != nil {
		return p, err
	}
	undoes := setupName // a volume or a tools member that is new has nothing of what setup made
	if s.kind == Check {
		undoes, p.bases = "", s.basesOf(src)
	}
	p.parts = []part{s.networkPart()} // it is of the step that comes first
	if p.bases.fill() {
		p.parts = in(record.Setup, "", slices.Concat(p.parts, s.volumeParts(src.tools, basesNote), []part{s.primePart(src, p.bases)})...)
	} else if len(src.services) > 0 {
		p.parts = in(record.Services, "", p.parts...)
	}
	for _, service := range src.services {
		p.parts = append(p.parts, in(record.Services, "", s.serviceParts(service, undoes, src.asked.again)...)...)
	}
	if p.bases.fill() {
		p.parts = append(p.parts, in(record.Tools, "", s.toolsPart(src, undoes, true))...)
	} else {
		p.parts = slices.Concat(p.parts, in(record.Tools, "", append(s.volumeParts(src.tools, undoes), s.toolsPart(src, undoes, false))...))
		if src.decl.Tools.Setup != "" {
			p.parts = append(p.parts, in(record.Setup, "", s.setupPart(src))...)
		}
	}
	var routes []router.Route
	var apps []part // after all the builds, which are one after the other
	var claims []string
	for _, sh := range src.apps {
		if !s.runs(sh.app) {
			continue
		}
		render, err := s.appRender(src, sh.app, func(string) string { return src.asked.when() })
		if err != nil {
			return p, fault.Change(err)
		}
		if s.kind == Check && s.spec.Kept[sh.app.Name] == "" {
			p.parts = append(p.parts, s.buildPart(sh)) // a build records a step of its own
		}
		apps = append(apps, in(record.App, sh.app.Name, s.appParts(src, sh.app, render)...)...)
		p.secrets = append(p.secrets, render.Secrets...)
		for _, claim := range render.Claims {
			if !slices.Contains(claims, claim) {
				claims = append(claims, claim)
			}
		}
		for _, port := range render.Ports {
			routes = append(routes, router.Route{Name: port.Name, Target: render.Pod, Port: port.Port})
		}
	}
	// each claim's volume once, before the apps, which start side by side: two apps that name one claim share it
	for _, claim := range claims {
		p.parts = append(p.parts, s.createPart(volumeKind, claim, ""))
	}
	p.parts = append(p.parts, apps...)
	if s.kind == Work {
		p.parts = append(p.parts, s.routesPart(routes))
	}
	return p, nil
}

// in puts parts in a step of the record, of an app or of none.
func in(step, app string, parts ...part) []part {
	for i := range parts {
		parts[i].step, parts[i].app = step, app
	}
	return parts
}

// source reads the folder, and refuses what cannot be made before anything starts.
func (s *System) source(ctx context.Context, now asked) (src source, err error) {
	src.asked = now
	if src.decl, src.services, err = s.read(); err != nil {
		return src, err
	}
	folders, wrong := src.decl.Tools.Folders()
	apps, err := s.shapes(src.decl)
	if err := errors.Join(fault.Change(wrong), err); err != nil {
		return src, err
	}
	src.folders, src.apps = folders, apps
	if src.tools, err = s.toolsSpec(src.decl, src.folders); err != nil {
		return src, err
	}
	if src.router, err = s.routerEnv(src.apps); err != nil {
		return src, err
	}
	src.tools.Network, src.tools.Env = s.spec.Name, append(src.tools.Env, s.appEnv(src.apps, src.router)...)
	// setup is made from the image, which holds the [dev] inputs (they name the lockfiles) as they are committed, and from
	// what the folder now holds of them that is not. The last path is no file: with no path at all, git gives all edits
	edits, err := change.Git(s.spec.Checkout, slices.Concat([]string{"diff", "--no-ext-diff", "--binary", "HEAD", "--"}, src.decl.Dev.Inputs, []string{".git/none"})...)
	if err != nil {
		return src, err
	}
	src.setup = specKey([]string{s.setupKey(src.decl, src.folders), edits})
	if s.kind != Check { // a check is of a commit, and starts its apps anew
		var inputs []string
		for _, sh := range src.apps {
			if s.runs(sh.app) && !sh.app.Reload {
				inputs = append(inputs, sh.app.Inputs()...)
			}
		}
		if src.files, err = change.Files(s.spec.Checkout, inputs); err != nil {
			return src, err
		}
		if s.edited, err = change.Git(s.spec.Checkout, append([]string{"--literal-pathspecs", "status", "--porcelain", "--untracked-files=all", "--"}, src.decl.Dev.Inputs...)...); err != nil {
			return src, err
		}
	}
	src.mounted, err = s.mounted()
	return src, err
}

// code is what the folder holds now of an app's inputs: an app may read its code once, at its start. "" for one that takes
// edits by itself.
func (src source) code(a declaration.App) string {
	if a.Reload {
		return ""
	}
	var of []string
	for path, what := range src.files {
		if slices.ContainsFunc(a.Inputs(), func(in string) bool {
			in = filepath.Clean(in)
			return in == "." || path == in || strings.HasPrefix(path, in+"/")
		}) {
			of = append(of, path+" "+what)
		}
	}
	slices.Sort(of)
	return specKey(of)
}

// when is when names were passed, which stands for their values in a key: a key is a label, and holds no value.
func (a asked) when() string {
	when, _, _ := strings.Cut(a.passed, " ")
	return when
}

// names are the names that were passed.
func (a asked) names() []string {
	_, names, _ := strings.Cut(a.passed, " ")
	return strings.Fields(names)
}

// networkPart is the network, whose routes are to make again when it is new.
func (s *System) networkPart() part {
	args := []string{"--opt", "isolate=strict"}
	if s.kind == Attempt {
		args = append(args, "--internal") // it has no way out
	}
	return s.createPart(networkKind, s.spec.Name, "routes", args...)
}

// createPart is a network or a volume. Crate makes the volumes itself, since kube play takes one that is there, and labels
// none that it makes.
func (s *System) createPart(kind, name, undoes string, args ...string) part {
	key := strings.Join(args, " ")
	return part{kind: kind, name: name, key: key, undoes: undoes, make: func(ctx context.Context) error {
		_, err := s.call(ctx, slices.Concat([]string{kind, "create"}, args, s.labels(key), []string{name})...)
		return err
	}}
}

// serviceParts are a service's volumes, its Pod, which is made again when the services are asked for again, and the wait until
// it listens (listen.go).
func (s *System) serviceParts(service Service, undoes, again string) (parts []part) {
	for _, v := range emptyDirs(service.Document) {
		parts = append(parts, s.createPart(volumeKind, v, undoes))
	}
	runs := s.podPart(pod{name: service.Name, keyed: service.Document, aliases: service.Alias, also: again,
		document: func() (string, error) { return service.Document, nil }})
	return append(parts, runs, part{kind: stepKind, name: "ready " + service.Name, key: runs.key, make: func(ctx context.Context) error { return s.listens(ctx, service) }})
}

// volumeParts are the tools volumes.
func (s *System) volumeParts(tools member.Spec, undoes string) (parts []part) {
	for _, v := range tools.Volumes {
		parts = append(parts, s.createPart(volumeKind, v.Name, undoes))
	}
	return parts
}

// toolsPart is the tools member, over its volumes themselves or, with overlay, over what they hold as bases.
func (s *System) toolsPart(src source, undoes string, overlay bool) part {
	tools := src.tools
	tools.Volumes = slices.Clone(tools.Volumes)
	for i := range tools.Volumes {
		tools.Volumes[i].Overlay = overlay
	}
	key := specKey(append(runArgs(tools), src.mounted))
	tools.Labels = s.labels(key)
	return part{kind: containerKind, name: tools.Name, key: key, undoes: undoes, make: func(ctx context.Context) error {
		tools.Placement = s.placed
		_, err := s.call(ctx, runArgs(tools)...)
		return err
	}}
}

// setupPart is [tools] setup in the tools member. In a check it is a step of the run alone: its own note goes with the run.
func (s *System) setupPart(src source) part {
	return part{kind: stepKind, name: setupName, key: src.setup, make: func(ctx context.Context) error { return s.setup(ctx, src.decl.Tools.Setup) }}
}

// appRender is an app's definition as this kind runs it: a check its image, any other its dev server, with each name
// that was passed at its value.
func (s *System) appRender(src source, a declaration.App, value func(name string) string) (Render, error) {
	if s.kind == Check {
		return s.shape(a, cmp.Or(s.spec.Kept[a.Name], "localhost/"+s.appPod(a.Name)), nil)
	}
	return s.shape(a, "", s.dev(a, src.folders, src.router, src.asked.names(), value))
}

// buildPart is the image of an app of a check.
func (s *System) buildPart(sh shaped) part {
	return part{kind: stepKind, name: "build " + sh.app.Name, key: "built", make: func(ctx context.Context) error { return s.build(ctx, sh) }}
}

// appParts are an app's volumes, its Pod and, when it has a health command, the wait for it to pass.
func (s *System) appParts(src source, a declaration.App, r Render) (parts []part) {
	for _, v := range slices.Concat(emptyDirs(r.Document), r.Files) {
		parts = append(parts, s.createPart(volumeKind, v, ""))
	}
	runs := s.podPart(pod{name: r.Pod, keyed: r.Document, aliases: a.Name + ",alias=" + r.Pod, also: src.setup + src.mounted, app: a.Name,
		document: func() (string, error) {
			r, err := s.appRender(src, a, func(name string) string { return s.passed[name] })
			return r.Document, err
		}})
	runs.code = src.code(a)
	parts = append(parts, runs)
	if r.Health {
		parts = append(parts, part{kind: stepKind, name: "ready " + r.Pod, key: runs.key, make: func(ctx context.Context) error { return s.ready(ctx, r.Container) }})
	}
	return parts
}

// pod is the Pod of a document, a service's or an app's.
type pod struct {
	name, aliases string
	keyed, also   string                 // what its key is made from: the document with no value in it, and what else it is made again for
	app           string                 // the app it is, "" for a service
	document      func() (string, error) // what is played
}

func (s *System) podPart(p pod) part {
	args := []string{"--network", s.spec.Name + ":alias=" + p.aliases}
	if s.kind != Check { // a check starts with no pod
		args = append([]string{"--replace"}, args...)
	}
	key := specKey(append(slices.Clone(args), p.keyed, p.also))
	return part{kind: podKind, name: p.name, key: key, undoes: "ready " + p.name, make: func(ctx context.Context) error {
		text, err := p.document()
		if err == nil {
			text, err = label(text, p.name, append(s.labels(key), "--label="+appLabel+"="+p.app))
		}
		if err != nil {
			return err
		}
		return s.playDocument(ctx, text, args)
	}}
}

// routesPart is the router's routes to the apps' ports.
func (s *System) routesPart(routes []router.Route) part {
	return part{kind: stepKind, name: "routes", key: specKey([]string{fmt.Sprint(routes)}), make: func(context.Context) error {
		if len(routes) == 0 {
			return s.spec.Router.Remove(s.spec.Name, s.spec.Name)
		}
		if err := s.spec.Router.Add(s.spec.Name, s.spec.Name, routes); err != nil {
			return fmt.Errorf("app: its routes: %w", err)
		}
		return nil
	}}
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
