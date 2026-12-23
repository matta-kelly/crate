package system

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/member"
	"github.com/matta-kelly/crate/internal/router"
	"go.yaml.in/yaml/v3"
)

// part is one thing of a workspace as its folder asks for it: how to make it, and its key, which changes with what it
// is made from.
type part struct {
	kind  string
	name  string
	key   string   // "" for a thing that is never made again: a network, a volume
	needs []string // a pod's containers, by name: a pod that lacks one was not finished
	make  func(context.Context) error
	ready func(context.Context) error // waits until it answers; nil for none
}

// Level makes the workspace what its folder asks for now, and changes nothing that is so already. It never removes a
// data volume, and a step that fails is left as it is: the next Level goes on from there. What others may be using is
// changed only alone. The caller holds the change.
func (s *System) Level(ctx context.Context, held *change.Held) error {
	ctx = s.keepBudget(ctx)
	s.resolveEngine(ctx)
	if s.image == "" {
		if err := s.Image(ctx); err != nil {
			return err
		}
	}
	for {
		done, err := s.level(ctx, held)
		if done || err != nil {
			return err
		}
		// a part that is there must change: wait for the commands that use it, then look again, as they may take long
		fmt.Fprintf(s.out(), "crate: %s must change, and waits for the commands that run in it\n", s.spec.Name)
		if err := held.Alone(ctx); err != nil {
			return err
		}
	}
}

// errInUse is a change to a thing that is there, asked for by a caller that is not alone.
var errInUse = errors.New("in use")

func (s *System) level(ctx context.Context, held *change.Held) (done bool, err error) {
	decl, services, err := s.read()
	if err != nil {
		return false, err
	}
	folders, err := decl.Tools.Folders()
	if err != nil {
		return false, fault.Change(err)
	}
	apps, err := s.shapes(decl)
	if err != nil {
		return false, err
	}
	setup, err := s.levelSetupKey(decl, folders)
	if err != nil {
		return false, err
	}
	parts, tools, routes, err := s.parts(decl, folders, services, apps, setup)
	if err != nil {
		return false, err
	}
	things, err := Inventory(ctx)
	if err != nil {
		return false, err
	}
	have := map[string]Thing{}
	for _, t := range things {
		have[t.Kind+" "+t.Name] = t
	}
	var conflicts []error
	for _, p := range parts {
		if t, there := have[p.kind+" "+p.name]; there && t.ID() != s.spec.Home.ID {
			whose := "no change's"
			if t.ID() != "" {
				whose = fmt.Sprintf("change %s's, of %s", t.ID(), t.Folder())
			}
			conflicts = append(conflicts, fmt.Errorf("the %s %s is %s, not this folder's", p.kind, p.name, whose))
		}
	}
	if len(conflicts) > 0 {
		return false, fmt.Errorf("conflict: nothing is changed: %w", errors.Join(conflicts...))
	}

	alone := func() error {
		if held.Alone(expired) != nil {
			return errInUse
		}
		return nil
	}
	defer func() {
		if errors.Is(err, errInUse) {
			done, err = false, nil
		}
	}()
	last, err := held.Note("setup")
	if err != nil {
		return false, err
	}
	// setup runs in the tools member once it is there, before the apps, which run what it made
	setUp := func() error {
		if decl.Tools.Setup == "" || last == setup {
			return nil
		}
		if _, had := have[containerKind+" "+tools]; had {
			if err := alone(); err != nil {
				return err
			}
		}
		if err := held.SetNote("setup", ""); err != nil {
			return err
		}
		if err := s.setup(ctx, decl.Tools.Setup); err != nil {
			return err
		}
		return held.SetNote("setup", setup)
	}
	for _, p := range parts {
		t, there := have[p.kind+" "+p.name]
		same := there && t.Labels[keyLabel] == p.key && !slices.ContainsFunc(p.needs, func(c string) bool { return !slices.Contains(t.Members, c) })
		isTools := p.kind == containerKind
		acted := true
		switch {
		case !there || !same:
			if there {
				if err := alone(); err != nil {
					return false, err
				}
			}
			// what setup made is in the tools member and its volumes, so setup is not done once one of them is new
			if (isTools || p.kind == volumeKind) && last != "" {
				if err := held.SetNote("setup", ""); err != nil {
					return false, err
				}
				last = ""
			}
			if there {
				args := []string{"rm", "-f", "-v", "-t", "0", t.Ref}
				if p.kind == podKind {
					args = []string{"pod", "rm", "-f", "-t", "10", t.Ref}
				}
				if _, err := s.call(ctx, args...); err != nil {
					return false, err
				}
			}
			if err := p.make(ctx); err != nil {
				return false, err
			}
		case p.kind == podKind && !t.Whole:
			placement, err := s.place()
			if err != nil {
				return false, err
			}
			if err := s.startPod(ctx, t.Ref, placement); err != nil {
				return false, err
			}
		case isTools && !t.Whole:
			if _, err := s.place(); err != nil {
				return false, err
			}
			if _, err := s.call(ctx, "start", t.Ref); err != nil {
				return false, err
			}
		default:
			acted = false
		}
		if acted && p.ready != nil {
			if err := p.ready(ctx); err != nil {
				return false, err
			}
		}
		if isTools {
			if err := setUp(); err != nil {
				return false, err
			}
		}
	}
	return true, s.route(routes)
}

// expired is a context that ended: a lock asked for with it is taken now or not at all.
var expired = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

// parts is all the workspace is made of, in the order it is made: its network, its volumes, its services, its tools
// member, then its apps.
func (s *System) parts(decl declaration.Declaration, folders []string, services []Service, apps []shaped, setup string) (parts []part, tools string, routes []router.Route, err error) {
	name := s.spec.Name
	parts = append(parts, part{kind: networkKind, name: name, make: func(ctx context.Context) error {
		args := append([]string{"network", "create", "--opt", "isolate=strict"}, labelFlags(s.owned(""))...)
		_, err := s.call(ctx, append(args, name)...)
		return err
	}})
	spec, err := s.toolsSpec(decl, folders)
	if err != nil {
		return nil, "", nil, err
	}
	env, err := s.appEnv(apps)
	if err != nil {
		return nil, "", nil, err
	}
	spec.Env = append(spec.Env, env...)
	var volumes []string
	for _, v := range spec.Volumes {
		volumes = append(volumes, v.Name)
	}
	// a service's volume is made here, with its labels, before kube play finds it: play gives a volume none
	for _, service := range services {
		for _, v := range volumesOf(service.Document) {
			if strings.HasPrefix(v, name+"-") {
				volumes = append(volumes, v)
			}
		}
	}
	for _, v := range volumes {
		parts = append(parts, part{kind: volumeKind, name: v, make: func(ctx context.Context) error {
			_, err := s.call(ctx, append(append([]string{"volume", "create"}, labelFlags(s.owned(""))...), v)...)
			return err
		}})
	}
	for _, service := range services {
		p, err := s.pod(service.Name, service.Document, "", []string{"--network", name + ":alias=" + service.Alias})
		if err != nil {
			return nil, "", nil, err
		}
		parts = append(parts, p)
	}
	key := specKey(s.runArgs(spec))
	parts = append(parts, part{kind: containerKind, name: spec.Name, key: key, make: func(ctx context.Context) error {
		placement, err := s.place()
		if err != nil {
			return err
		}
		placed := spec
		placed.Placement = placement
		placed.Labels = s.owned(key)
		_, err = s.call(ctx, s.runArgs(placed)...)
		return err
	}})
	if len(folders) == 0 {
		folders = []string{member.DefaultFolder}
	}
	for _, sh := range apps {
		if !s.runs(sh.app) {
			continue
		}
		dev := &Dev{Image: s.image, Checkout: s.spec.Checkout, Command: sh.app.Command, Env: slices.Clone(s.spec.Env)}
		for _, folder := range folders {
			dev.Volumes = append(dev.Volumes, DevVolume{Name: member.VolumeName(name, folder), Path: filepath.Join(s.spec.Checkout, folder)})
		}
		for _, mount := range s.spec.Mounts {
			dev.Mounts = append(dev.Mounts, mount.Path)
		}
		r, err := s.shape(sh.app, "", dev)
		if err != nil {
			return nil, "", nil, fault.Change(err)
		}
		// an app runs what setup made, so it is made again when setup's key changes
		p, err := s.pod(r.Pod, r.Document, setup, []string{"--network", name + ":alias=" + sh.app.Name + ",alias=" + r.Pod})
		if err != nil {
			return nil, "", nil, err
		}
		if r.Health {
			p.ready = func(ctx context.Context) error { return s.ready(ctx, r.Container) }
		}
		parts = append(parts, p)
		for _, port := range r.Ports {
			routes = append(routes, router.Route{Name: port.Name, Target: r.Pod, Port: port.Port})
		}
	}
	return parts, spec.Name, routes, nil
}

// pod is a rendered document as a part: its key is the document's, and more's, and its Pod carries the labels.
func (s *System) pod(name, document, more string, args []string) (part, error) {
	sum := sha256.Sum256([]byte(document + "\x00" + more + "\x00" + strings.Join(args, " ")))
	key := hex.EncodeToString(sum[:8])
	documents := splitDocuments(document)
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(documents[0]), &root); err != nil {
		return part{}, err
	}
	labels := ensureMap(ensureMap(documentRoot(&root), "metadata"), "labels")
	for name, value := range s.owned(key) {
		setField(labels, name, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: yaml.DoubleQuotedStyle})
	}
	first, err := yaml.Marshal(&root)
	if err != nil {
		return part{}, err
	}
	documents[0] = string(first)
	var needs []string
	for _, c := range field(field(documentRoot(&root), "spec"), "containers").Content {
		needs = append(needs, name+"-"+scalar(c, "name"))
	}
	return part{kind: podKind, name: name, key: key, needs: needs, make: func(ctx context.Context) error {
		placement, err := s.place()
		if err != nil {
			return err
		}
		return s.playDocument(ctx, strings.Join(documents, "\n---\n"), args, placement)
	}}, nil
}

// levelSetupKey is the key of what setup makes: setupKey, and the [dev] inputs as the folder holds them now, committed or
// not, as they name the lockfiles.
func (s *System) levelSetupKey(decl declaration.Declaration, folders []string) (string, error) {
	h := sha256.New()
	fmt.Fprintln(h, s.setupKey(decl, folders))
	for _, input := range decl.Dev.Inputs {
		err := filepath.WalkDir(filepath.Join(s.spec.Checkout, input), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			fmt.Fprintf(h, "%s %x\n", path, sha256.Sum256(data))
			return err
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}
