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
	"time"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/limit"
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

// The notes of a change that say what its up asked for: that it is an attempt, when names were last passed (up -e) and
// which, never a value, and when its services were last asked for again. secretsNote is the podman secrets it may have.
const attemptNote, passedNote, againNote, secretsNote = "attempt", "passed", "again", "secrets"

// Level makes the workspace what its folder asks for now, changes nothing that is so already, and never removes a volume.
// It gives the change held as a command's, so what the caller runs meets just that, and the caller releases it.
func (s *System) Level(ctx context.Context) (held *change.Held, err error) {
	ctx = s.keepBudget(ctx)
	s.resolveEngine(ctx)
	if s.attempt() && s.spec.Kind != Attempt {
		fmt.Fprintf(s.out(), "crate: %s is an attempt, with no way out and no route, until crate down\n", s.spec.Name)
		s.spec.Kind = Attempt
	}
	if len(s.spec.Pass) > 0 {
		s.passed = stamp() + " " + strings.Join(s.spec.Pass, " ")
	}
	step := s.spec.Record.Step(record.Hold)
	if s.spec.Kind == Attempt { // the machine counts these
		if err = s.turn(); err == nil {
			defer func() { // it is an attempt's for as long as its network is there, and no turn of one that was refused
				if s.slot.Bind(); change.Note(s.spec.Checkout, attemptNote) == "" {
					s.slot.Release()
				}
			}()
		}
	}
	alone := s.passed+s.again != ""
	if err == nil {
		held, err = s.lock(ctx, alone)
	}
	step.End(err)
	if err != nil {
		return nil, err
	}
	if err := s.Image(ctx); err != nil {
		held.Release()
		return nil, err
	}
	up, cancel := context.WithTimeout(ctx, limit.Up())
	defer cancel()
	for {
		same, err := s.level(up, held, alone)
		if same {
			if s.skipped {
				fmt.Fprintln(s.out(), "crate: setup has not passed for what this folder holds now, so the command runs in an environment that does not match it")
			}
			return held, held.Share()
		}
		held.Release()
		if err != nil {
			return nil, err
		}
		alone = true
		if held, err = s.lock(ctx, alone); err != nil {
			return nil, err
		}
	}
}

// attempt says whether the workspace was made as one: it is one until its down, whoever asks.
func (s *System) attempt() bool { return change.Note(s.spec.Checkout, attemptNote) != "" }

// Same says whether the workspace is what its folder asks for now, by the things podman keeps, and changes nothing.
func (s *System) Same(ctx context.Context, things []Thing) (same bool, err error) {
	if s.attempt() {
		s.spec.Kind = Attempt
	}
	s.known = things
	if s.image, err = devimage.Tag(devimage.Options{Root: s.spec.Checkout}); err != nil {
		return false, err
	}
	return s.level(ctx, nil, false)
}

// Services makes the services again, with their data, and the rest as Level does.
func (s *System) Services(ctx context.Context) (*change.Held, error) {
	s.again = stamp()
	return s.Level(ctx)
}

func stamp() string { return fmt.Sprint(time.Now().UnixNano()) }

// Down ends the change for its owner: all it runs and its data, never its folder, and nothing that is not its own. With
// left, it is asked for from outside, and ends only a change that no folder is there for.
func (s *System) Down(ctx context.Context, left bool) error {
	held, err := s.lock(ctx, true)
	if err != nil {
		return err
	}
	defer held.Release()
	proof := change.Asked(s.spec.Checkout)
	if left {
		if proof, err = change.Left(s.spec.Checkout); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limit.Up())
	defer cancel()
	if err := Remove(ctx, held, proof, s.spec.Router, s.out()); err != nil {
		return err
	}
	things, err := Inventory(ctx)
	if theirs := others(things, s.spec.Checkout, s.spec.Name); err == nil && !left && len(theirs) > 0 {
		return conflict(s.spec.Name, theirs)
	}
	return err
}

// Land ends the change whose folder landed, sent as the one commit and on main as the other: its folder and its branch, then
// all it runs and its data. Else it is kept, and the error says why. What is read before the lock only saves a wait for it.
func (s *System) Land(ctx context.Context, sent, as string) error {
	if _, err := change.Landed(s.spec.Checkout, sent, as); err != nil {
		return err
	}
	held, err := s.lock(ctx, true)
	if err != nil {
		return err
	}
	defer held.Release()
	ctx, cancel := context.WithTimeout(ctx, limit.Up())
	defer cancel()
	things, err := Inventory(ctx)
	if err == nil {
		err = Stop(ctx, held, things) // so that nothing of it writes in the folder from here
	}
	if err != nil {
		return err
	}
	proof, err := change.Landed(s.spec.Checkout, sent, as)
	if err == nil {
		err = held.RemoveFolder(proof)
	}
	if err != nil {
		return err
	}
	if err := Remove(ctx, held, proof, s.spec.Router, s.out()); err != nil {
		fmt.Fprintf(s.out(), "crate: the folder is gone, and not all that ran for it: crate down %s ends the rest\n%v\n", s.spec.Checkout, err)
	}
	return nil
}

// lock holds the workspace's name for the change, and says for whom when it has to wait. Its folder is seen by that.
func (s *System) lock(ctx context.Context, alone bool) (*change.Held, error) {
	soon, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	held, err := change.Hold(soon, s.spec.Checkout, s.spec.Name, alone)
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(s.out(), "crate: %s waits for %s\n", s.spec.Name, cmp.Or(strings.Join(change.Users(s.spec.Name), ", "), "a crate command that is in it"))
		long, cancel := context.WithTimeout(ctx, limit.Up())
		defer cancel()
		held, err = change.Hold(long, s.spec.Checkout, s.spec.Name, alone)
	}
	if err != nil {
		return nil, err
	}
	return held, change.Seen(s.spec.Checkout)
}

// level compares each part with what is there, and says whether they are the same. With act it makes them the same,
// but after a podman that was killed or failed it only clears what that left, and the next look makes it all again.
func (s *System) level(ctx context.Context, held *change.Held, act bool) (same bool, err error) {
	things := s.known
	if things == nil {
		if things, err = Inventory(ctx); err != nil {
			return false, err
		}
	}
	have := map[string]Thing{}
	for _, t := range things {
		have[t.Kind+" "+t.Name] = t
	}
	passed := cmp.Or(s.passed, change.Note(s.spec.Checkout, passedNote))
	parts, secrets, err := s.parts(ctx, passed)
	if err != nil {
		return false, err
	}
	theirs := others(things, s.spec.Checkout, s.spec.Name) // by name, whether the folder asks for it or not
	for _, p := range parts {
		if t, there := have[p.kind+" "+p.name]; there && t.Folder() != s.spec.Checkout && !slices.ContainsFunc(theirs, func(o Thing) bool { return o.Ref == t.Ref }) {
			theirs = append(theirs, t)
		}
	}
	if len(theirs) > 0 {
		return false, conflict(s.spec.Name, theirs)
	}
	if s.spec.Kind == Attempt && change.Note(s.spec.Checkout, attemptNote) == "" && len(Of(things, s.spec.Checkout)) > 0 {
		return false, fmt.Errorf("this checkout's workspace %s is up: an attempt runs in a worktree of its own, so run crate down first", s.spec.Name)
	}
	wanted := strings.Join(secrets, " ")
	whole := change.Note(s.spec.Checkout, networkKind) != ""
	if !whole && !act {
		return false, nil
	}
	if act {
		_, err = s.place()
		err = errors.Join(err, held.SetNote(change.NameNote, s.spec.Name), held.SetNote(passedNote, passed),
			held.SetNote(againNote, cmp.Or(s.again, change.Note(s.spec.Checkout, againNote))),
			held.SetNote(secretsNote, strings.TrimSpace(change.Note(s.spec.Checkout, secretsNote)+" "+wanted)))
		if s.spec.Kind == Attempt {
			err = errors.Join(err, held.SetNote(attemptNote, "yes"))
		}
		if err != nil {
			return false, err
		}
	}
	if !whole {
		return false, held.While(networkKind, "whole", func() error { return dropAll(ctx, held, things, s.spec.Router, s.out()) })
	}
	for _, t := range Of(things, s.spec.Checkout) { // what the folder does not ask for now goes, but never its data
		if t.Kind != volumeKind && !slices.ContainsFunc(parts, func(p part) bool { return p.kind == t.Kind && p.name == t.Name }) {
			parts = append(parts, part{kind: t.Kind, name: t.Name, key: "gone", undoes: "gone", make: func() error { return drop(ctx, t, s.out()) }})
		}
	}
	if at := slices.IndexFunc(parts, func(p part) bool { return p.name == setupName }); s.spec.NoSetup && at >= 0 && change.Note(s.spec.Checkout, setupName) != parts[at].key {
		s.skipped, parts, wanted = true, parts[:at], change.Note(s.spec.Checkout, secretsNote) // its apps wait for setup too, and stay as they are
		secrets = strings.Fields(wanted)
	}
	differs := func(p part) bool {
		t, there := have[p.kind+" "+p.name]
		switch note := change.Note(s.spec.Checkout, p.name); {
		case p.kind == stepKind:
			return note != p.key && !(s.spec.Command && note == unwell+p.key)
		case !there || t.Labels[keyLabel] != p.key:
			return true
		case p.app != "" && p.kind == podKind && s.spec.Command: // an app that stopped by itself holds no command back
			return !t.Running
		}
		return !t.Whole
	}
	if !act && (slices.ContainsFunc(parts, differs) || change.Note(s.spec.Checkout, secretsNote) != wanted) {
		return false, nil
	}
	var step *record.Step
	defer func() { step.End(err) }()
	for i, p := range parts {
		todo := differs(p)
		if (i == 0 || p.step != parts[i-1].step || p.app != parts[i-1].app) && (todo || p.step != record.Setup) { // setup is a step only when it runs
			step.End(nil)
			if step = nil; p.step != "" {
				step = s.spec.Record.Step(p.step).For(p.app)
			}
		}
		if !todo {
			continue
		}
		t, there := have[p.kind+" "+p.name]
		same := there && t.Labels[keyLabel] == p.key
		do := p.make
		switch {
		case same && p.kind == podKind:
			do = func() error { return s.startPod(ctx, t.Ref, s.placed) }
		case same:
			do = func() error { _, err := s.call(ctx, "start", t.Ref); return err }
		case there && (p.kind == containerKind || p.app != ""): // --replace leaves the volumes of a container's image, and waits for an app
			do = func() error { return errors.Join(drop(ctx, t, s.out()), p.make()) }
		}
		note, text := p.name, p.key
		if p.kind != stepKind {
			note, text = networkKind, "whole"
			if p.undoes != "" {
				err = held.SetNote(p.undoes, "")
			}
			if err != nil {
				return false, err
			}
		}
		err := held.While(note, text, do)
		if err != nil && ctx.Err() == nil && s.spec.Command && p.kind == stepKind && p.app != "" {
			fmt.Fprintf(s.out(), "crate: the command runs, though not all of its workspace does: %v\n", err)
			err = held.SetNote(note, unwell+text)
		}
		if err != nil && ctx.Err() == nil && p.name == setupName {
			err = fmt.Errorf("%w\nto mend it from inside the workspace: crate run --no-setup <command>", err)
		}
		if err != nil {
			return false, err
		}
	}
	if act {
		err = errors.Join(dropSecrets(ctx, held, secrets, s.out()), held.SetNote(secretsNote, wanted))
	}
	return err == nil, err
}

// setupName is the step of [tools] setup, and its note.
const setupName = "setup"

// unwell begins the note of an app that did not pass its health command: up asks again, and a command does not wait for it.
const unwell = "unwell "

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
		args := []string{"--replace", "--network", s.spec.Name + ":alias=" + aliases}
		key = specKey(append(args, keyed, also))
		add(podKind, name, key, "ready "+name, func() error {
			text, err := document()
			if err == nil {
				text, err = label(text, name, append(s.labels(key), "--label="+appLabel+"="+app))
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
			ground(volumeKind, v, setupName) // made here, since kube play takes one that is there, and labels none it makes
		}
		pod(service.Name, service.Document, service.Alias, again, func() (string, error) { return service.Document, nil })
	}
	at = record.Tools
	for _, v := range tools.Volumes {
		ground(volumeKind, v.Name, setupName)
	}
	tools.Network, tools.Env = s.spec.Name, append(tools.Env, env...)
	key := specKey(append(s.runArgs(tools), mounted))
	tools.Labels = s.labels(key)
	add(containerKind, tools.Name, key, setupName, func() error {
		tools.Placement = s.placed
		_, err := s.call(ctx, s.runArgs(tools)...)
		return err
	})
	if at = record.Setup; decl.Tools.Setup != "" {
		add(stepKind, setupName, setup, "", func() error { return s.setup(ctx, decl.Tools.Setup) })
	}
	var routes []router.Route
	for _, sh := range apps {
		if !s.runs(sh.app) {
			continue
		}
		at, app = record.App, sh.app.Name
		// a name's value is in no key, as a key is a label: when it was passed stands for it
		r, err := s.shape(sh.app, "", s.dev(sh.app, folders, routerEnv, names, func(string) string { return when }))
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
			r, err := s.shape(sh.app, "", s.dev(sh.app, folders, routerEnv, names, os.Getenv))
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
