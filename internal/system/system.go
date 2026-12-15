// Package system makes a workspace as a running system from its checkout's declaration: its network, its
// services as a pod each, its tools member, its setup, its app and its routes, and its removal.
package system

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/fetch"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/member"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/record"
)

// The four kinds of a system, as the machine names them.
const (
	Work       = machine.Work
	Attempt    = machine.Attempt
	Check      = machine.Check
	Postsubmit = machine.Postsubmit
)

// Mount is a host folder the caller adds, read-only, at the same path inside.
type Mount struct {
	Path string
}

// Spec is one system. Kind is one of the four; Name is a queue run's or postsubmit's name, or a workspace's; Checkout is the
// folder that holds crate.toml. Keep names the volumes a gate's Up leaves in place when it clears a crash's
// system, and Out is where Up's and Remove's steps and failures go.
type Spec struct {
	Kind        string
	Name        string
	Checkout    string
	Mounts      []Mount
	Env         []string
	Pass        []string // names the dev server takes from the caller's env by name alone (crate up -e); nil for none
	Keep        []string
	Out         io.Writer
	Router      Router            // a person's workspace's routes; nil for none
	Image       string            // the tools member's image when the caller has one; "" for the repo's dev image
	Record      *record.Run       // the run that records Hold's, Image's and Up's steps; nil for none
	Annotations map[string]string // each built app's image annotations (ship.Annotations); nil for none
	// Apps names the apps a check and postsubmit build and play; a workspace and an attempt run each app's dev server
	Apps []string
}

// System is a system of one name on one machine.
type System struct {
	m      machine.Machine
	spec   Spec
	slot   machine.Slot
	bound  bool
	image  string
	played []Service
	// the apps it played, so its down removes one that crate.toml no longer names
	playedApps            []declaration.App
	placed                machine.Placement // the system's slice, from its last place; "" before it or on a machine that places nothing
	remote                func() bool       // whether podman is a client of a remote engine; engineRemote when nil
	engineKnown, engineIs bool              // the answer of engineRemote, kept by resolveEngine
	budget                *process.Budget   // the budget of waiting for a busy store of the run that made this system (Image, Up), kept for its down
	release               []func()          // lets go of the Secrets held as the run's (secrets.Hold), when the system is down
}

// New makes a system on m. It starts nothing.
func New(m machine.Machine, spec Spec) *System { return &System{m: m, spec: spec} }

// keepBudget is ctx with the budget of waiting for a busy store of the run it belongs to, made now when it has none, and
// keeps it, so the down of this system waits within the same one and not within a budget of its own.
func (s *System) keepBudget(ctx context.Context) context.Context {
	ctx = process.EnsureBudget(ctx, limit.Busy())
	s.budget = process.BudgetOf(ctx)
	return ctx
}

// storeCtx is base with the run's budget of waiting for a busy store (keepBudget), or a new one for a system that was
// not made by a run.
func (s *System) storeCtx(base context.Context) context.Context {
	if s.budget != nil {
		return process.WithBudget(base, s.budget)
	}
	return process.EnsureBudget(base, limit.Busy())
}

// Made says whether the system's network exists, so the caller made it at least once.
func (s *System) Made() (bool, error) {
	return s.networkExists(process.EnsureBudget(context.Background(), limit.Busy()))
}

// Hold waits for the system's slot on its machine, bounded by limit.Hold.
func (s *System) Hold() (err error) {
	if err := CheckName(s.spec.Name); err != nil {
		return err
	}
	step := s.spec.Record.Step(record.Hold)
	defer func() { step.End(err) }()
	type held struct {
		slot machine.Slot
		err  error
	}
	waiting := make(chan held, 1)
	go func() {
		slot, err := s.m.Hold(s.spec.Kind, s.spec.Name)
		waiting <- held{slot: slot, err: err}
	}()
	select {
	case h := <-waiting:
		if h.err != nil {
			return h.err
		}
		if h.slot == nil {
			return fmt.Errorf("hold: the machine gave no slot for %s", s.spec.Name)
		}
		s.slot = h.slot
		return nil
	case <-time.After(limit.Hold()):
		go func() {
			if h := <-waiting; h.slot != nil {
				h.slot.Release()
			}
		}()
		return fmt.Errorf("hold: waited past the limit of %s for a slot for %s", limit.Hold(), s.spec.Name)
	}
}

// Image puts the system's dev image on the machine, placed through its machine's Place, until ctx ends: the check's own,
// so a stop of the check stops it. A Spec that names an image takes that one.
func (s *System) Image(ctx context.Context) error {
	if s.spec.Image != "" {
		s.image = s.spec.Image
		return nil
	}
	step := s.spec.Record.Step(record.Image)
	placement, err := s.place()
	if err != nil {
		step.End(err)
		return err
	}
	tag, _, err := devimage.Local(s.keepBudget(ctx), devimage.Options{Root: s.spec.Checkout, Stderr: s.out()}, placement)
	step.End(err)
	if err != nil {
		return err
	}
	s.image = tag
	return nil
}

// Up makes the network, the services, the tools member, the setup and the app, all by ctx.
func (s *System) Up(ctx context.Context) (err error) {
	ctx = s.keepBudget(ctx) // every lookup of the store in this up waits within one budget
	s.resolveEngine(ctx)    // whether the engine is remote: asked here, within the budget, and never inside runArgs
	decl, services, err := s.read()
	if err != nil {
		return err
	}
	folders, err := decl.Tools.Folders()
	if err != nil {
		return fault.Change(err)
	}
	apps, err := s.shapes(decl)
	if err != nil {
		return err
	}
	if s.spec.Kind == Attempt {
		made, err := s.Made()
		if err != nil {
			return err
		}
		if made {
			if s.slot != nil {
				s.slot.Release()
				s.slot = nil
			}
			return fmt.Errorf("this checkout's workspace %s is up: an attempt runs in a worktree of its own, so run crate down first", s.spec.Name)
		}
	}
	if s.spec.Kind == Check || s.spec.Kind == Postsubmit {
		if err := s.remove(s.spec.Keep, false); err != nil {
			return err
		}
	}
	defer func() {
		if err != nil {
			_ = s.remove(s.spec.Keep, true)
		}
	}()

	step := s.spec.Record.Step(record.Services)
	if err := s.network(ctx); err != nil {
		step.End(err)
		return err
	}
	if s.slot != nil && !s.bound {
		s.slot.Bind()
		s.bound = true
	}
	err = s.play(ctx, services, false)
	if len(services) > 0 || err != nil {
		step.End(err)
	}
	if err != nil {
		return err
	}

	// A check's and postsubmit's setup runs once per key (warm.go). Readying the bases is the setup step, unless the
	// label already sent setup to the tools member: then that is.
	readied := ""
	if s.gate() && decl.Tools.Setup != "" {
		step = s.spec.Record.Step(record.Setup)
		readied, err = s.warm(ctx, decl, folders)
		if err != nil || readied != run {
			step.End(err)
		}
		if err != nil {
			return err
		}
	}
	overlay := readied == kept || readied == primed

	step = s.spec.Record.Step(record.Tools)
	created, err := s.tools(ctx, decl, folders, apps, overlay)
	step.End(err)
	if err != nil {
		return err
	}
	if created && decl.Tools.Setup != "" && !overlay {
		step = s.spec.Record.Step(record.Setup)
		err := s.setup(ctx, decl.Tools.Setup)
		step.End(err)
		if err != nil {
			return err
		}
	}
	return s.apps(ctx, folders, apps)
}

// network makes the system's network when it is not there. An attempt's has no way out.
func (s *System) network(ctx context.Context) error {
	made, err := s.networkExists(ctx)
	if err != nil {
		return err
	}
	if !made {
		args := []string{"network", "create", "--opt", "isolate=strict"}
		if s.spec.Kind == Attempt {
			args = append(args, "--internal")
		}
		args = append(args, s.spec.Name)
		if _, err := s.call(ctx, args...); err != nil {
			return err
		}
	}
	return nil
}

// Run runs argv in the tools member, with each of env, a name, given the caller's value of it (podman exec -e NAME).
// A stdin that is not nil is the command's (podman exec -i), and a terminal one is its terminal too (-t). Its output
// goes to stdout and stderr, kept apart.
func (s *System) Run(ctx context.Context, argv, env []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	dir := s.spec.Checkout
	if wd, err := os.Getwd(); err == nil && within(s.spec.Checkout, wd) {
		dir = wd
	}
	args := []string{"exec", "--workdir", dir}
	if stdin != nil {
		args = append(args, "-i")
		if f, ok := stdin.(*os.File); ok && terminal(f) {
			args = append(args, "-t")
		}
	}
	for _, name := range env {
		args = append(args, "-e", name)
	}
	args = append(args, s.spec.Name+"-tools")
	args = append(args, argv...)
	err := process.Run(ctx, process.Call{Name: "run", Prog: "podman", Args: args, Stdin: stdin, Stdout: stdout, Stderr: stderr,
		Foreground: true})
	if ctx.Err() != nil {
		return 1, fmt.Errorf("run: stopped when its context ended: %w", ctx.Err())
	}
	if code := process.ExitCode(err); code > 0 {
		return code, nil
	}
	return 0, err
}

// Services makes the services again, with the tools member left running.
func (s *System) Services() error {
	_, services, err := s.read()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit.Up())
	defer cancel()
	return s.play(ctx, services, true)
}

// Logs writes a member's output to out: the tools member's, an app's by its name, or a service's.
func (s *System) Logs(member string, out io.Writer) error {
	name := s.spec.Name + "-tools"
	if member != "" && member != "tools" {
		name = s.spec.Name + "-" + member + "-" + member
		if decl, _, err := s.read(); err == nil {
			for _, a := range decl.Apps {
				if a.Name != member {
					continue
				}
				r, err := s.shape(a, "", nil)
				if err != nil {
					return fmt.Errorf("logs %s: %w", member, err)
				}
				name = r.Container
			}
		}
	}
	if err := process.Run(context.Background(), process.Call{Name: "podman logs", Prog: "podman", Args: []string{"logs", name},
		Stdout: out, Stderr: out, Limit: limit.Podman()}); err != nil {
		return fmt.Errorf("logs %s: %w", member, err)
	}
	return nil
}

// Remove removes the system, all but the named volumes, and releases its slot.
func (s *System) Remove(keep []string) error { return s.remove(keep, true) }

// remove takes the system apart. It releases the slot only when it finishes, and writes a line only for a
// part it found and removed, so a second down says nothing.
func (s *System) remove(keep []string, release bool) error {
	defer func() {
		for _, r := range s.release {
			r()
		}
		s.release = nil
	}()
	ctx, cancel := context.WithTimeout(s.storeCtx(context.Background()), limit.Up())
	defer cancel()
	kept := map[string]bool{}
	for _, name := range keep {
		kept[name] = true
	}

	decl, services, err := s.read()
	if err != nil {
		services = s.played
		decl = declaration.Declaration{}
	}
	var tools []string
	if err == nil {
		if folders, ferr := decl.Tools.Folders(); ferr == nil {
			for _, folder := range folders {
				tools = append(tools, member.VolumeName(s.spec.Name, folder))
			}
		}
	}
	var serviceVolumes []string
	for _, service := range services {
		serviceVolumes = append(serviceVolumes, volumesOf(service.Document)...)
	}

	if err := s.removeApps(ctx, decl.Apps, kept); err != nil {
		return err
	}
	for _, service := range services {
		made, err := s.podExists(ctx, service.Name)
		if err != nil {
			return err
		}
		if made {
			if _, err := s.call(ctx, "pod", "rm", "-f", service.Name); err != nil {
				return fmt.Errorf("down: the pod %s is still there: %w", service.Name, err)
			}
		}
	}

	// what is left of a run that was killed: pods and containers of this system's name that its own declaration does not
	// name (a service of another commit, an app since removed)
	if s.gate() {
		if err := s.removeNamed(ctx); err != nil {
			return err
		}
	}

	// the tools member, and a prime a stopped run left (warm.go)
	for _, container := range []string{s.spec.Name + "-tools", s.spec.Name + "-prime"} {
		made, err := s.containerExists(ctx, container)
		if err != nil {
			return err
		}
		if made {
			if _, err := s.call(ctx, "rm", "-f", "-t", "0", container); err != nil {
				return fmt.Errorf("down: the container %s is still there: %w", container, err)
			}
		}
	}

	for _, volume := range append(tools, serviceVolumes...) {
		if kept[volume] {
			continue
		}
		made, err := s.volumeExists(ctx, volume)
		if err != nil {
			return err
		}
		if made {
			if _, err := s.call(ctx, "volume", "rm", volume); err != nil {
				return fmt.Errorf("down: the volume %s is still there: %w", volume, err)
			}
		}
	}

	made, err := s.networkExists(ctx)
	if err != nil {
		return err
	}
	if made {
		if _, err := s.call(ctx, "network", "rm", s.spec.Name); err != nil {
			return fmt.Errorf("down: the network %s is still there: %w", s.spec.Name, err)
		}
	}
	if err := os.RemoveAll(s.fetchedDir()); err != nil {
		return fmt.Errorf("down: the fetched layout is still there: %w", err)
	}
	// Its members are gone, so its own slice goes too.
	if err := s.m.Unplace(s.spec.Kind, s.spec.Name); err != nil {
		return fmt.Errorf("down: the slice of %s is still there: %w", s.spec.Name, err)
	}
	s.placed = ""

	if release && s.slot != nil {
		s.slot.Release()
		s.slot = nil
		s.bound = false
	}
	return nil
}

// removeNamed removes each pod and container of a check's or postsubmit's name that is still there: those whose name
// starts with <system>-. The name is a slot's (crate-<repo>-check-<n>), and the run holds the slot while it runs, so a
// pod or a container of that name that no live run made is what a killed run left. A workspace is not swept this way:
// its name is a folder's, and another workspace's may begin with it. A name that only begins the same way
// (crate-repo-check-1 and crate-repo-check-10) is no match: the dash ends it.
func (s *System) removeNamed(ctx context.Context) error {
	prefix := s.spec.Name + "-"
	for _, list := range []struct {
		ask, remove []string
	}{
		{[]string{"pod", "ls", "--format", "{{.Name}}"}, []string{"pod", "rm", "-f"}},
		{[]string{"ps", "-a", "--format", "{{.Names}}"}, []string{"rm", "-f", "-t", "0"}},
	} {
		out, err := lookup(ctx, list.ask...)
		if err != nil {
			return err
		}
		for _, name := range strings.Fields(out) {
			if !strings.HasPrefix(name, prefix) {
				continue
			}
			if _, err := s.call(ctx, append(append([]string(nil), list.remove...), name)...); err != nil {
				return fmt.Errorf("down: %s is still there: %w", name, err)
			}
		}
	}
	return nil
}

// play makes each service a pod of its own. One that is there is started, with its data, unless remake is true:
// then it is made again.
func (s *System) play(ctx context.Context, services []Service, remake bool) error {
	for _, service := range services {
		made, err := s.podExists(ctx, service.Name)
		if err != nil {
			return err
		}
		if made && remake {
			if _, err := s.call(ctx, "pod", "rm", "-f", service.Name); err != nil {
				return err
			}
		}
		placement, err := s.place()
		if err != nil {
			return err
		}
		if made && !remake {
			err = s.startPod(ctx, service.Name, placement)
		} else {
			err = s.playOne(ctx, service, placement)
		}
		if err != nil {
			return err
		}
	}
	s.played = services
	return nil
}

// toolsSpec is the tools member's spec: the preset, the caller's mounts read-only, and its env. With [tools] fetch,
// the system's fetched layout too, read-only at fetch.Path, which CRATE_FETCHED names. Every tools member also reads
// the change_event contract at record.SchemaPath, which CRATE_CHANGE_EVENT_SCHEMA names.
func (s *System) toolsSpec(decl declaration.Declaration, folders []string) (member.Spec, error) {
	memory, err := member.Memory()
	if err != nil {
		return member.Spec{}, err
	}
	spec := member.Tools(member.ToolsOptions{
		System:  s.spec.Name,
		Root:    s.spec.Checkout,
		Image:   s.image,
		Folders: folders,
		Env:     decl.Tools.Env,
		Memory:  memory,
	})
	for _, mount := range s.spec.Mounts {
		spec.Mounts = append(spec.Mounts, member.Mount{Source: mount.Path, Target: mount.Path, ReadOnly: true})
	}
	if decl.Tools.Fetch != "" {
		dir := s.fetchedDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return member.Spec{}, err
		}
		spec.Mounts = append(spec.Mounts, member.Mount{Source: dir, Target: fetch.Path, ReadOnly: true})
		spec.Env = append(spec.Env, "CRATE_FETCHED="+fetch.Path)
	}
	// the change_event contract, read-only at record.SchemaPath, which CRATE_CHANGE_EVENT_SCHEMA names
	schema, err := record.WriteSchema()
	if err != nil {
		return member.Spec{}, err
	}
	spec.Mounts = append(spec.Mounts, member.Mount{Source: schema, Target: record.SchemaPath, ReadOnly: true})
	spec.Env = append(spec.Env, record.SchemaEnv+"="+record.SchemaPath)
	spec.Env = append(spec.Env, s.spec.Env...)
	return spec, nil
}

// tools makes or starts the tools member, with the env it reaches the apps by, and says whether it is new, so setup
// runs once. With overlay, its volumes are the kept ones as overlays (warm.go).
func (s *System) tools(ctx context.Context, decl declaration.Declaration, folders []string, apps []shaped, overlay bool) (bool, error) {
	spec, err := s.toolsSpec(decl, folders)
	if err != nil {
		return false, err
	}
	appEnv, err := s.appEnv(apps)
	if err != nil {
		return false, err
	}
	spec.Env = append(spec.Env, appEnv...)
	for i := range spec.Volumes {
		spec.Volumes[i].Overlay = overlay
	}

	for _, volume := range spec.Volumes {
		made, err := s.volumeExists(ctx, volume.Name)
		if err != nil {
			return false, err
		}
		if !made {
			if _, err := s.call(ctx, "volume", "create", volume.Name); err != nil {
				return false, err
			}
		}
	}

	// The member as this up would make it, before its placement, which each start chooses again: an existing member
	// made another way (a new dev image, a mount, an env) is made again, its volumes kept, so setup runs once more.
	key := specKey(s.runArgs(spec))
	made, err := s.containerExists(ctx, spec.Name)
	if err != nil {
		return false, err
	}
	if made {
		label, err := lookup(ctx, "inspect", spec.Name, "--format", `{{index .Config.Labels "`+specLabel+`"}}`)
		if err != nil {
			return false, err
		}
		if label != key {
			if _, err := s.call(ctx, "rm", "-f", spec.Name); err != nil {
				return false, err
			}
			made = false
		}
	}
	if made {
		running, err := s.running(ctx, spec.Name)
		if err != nil {
			return false, err
		}
		if running {
			return false, nil
		}
		placement, err := s.place()
		if err != nil {
			return false, err
		}
		spec.Placement = placement
		if _, err := s.call(ctx, "start", spec.Name); err != nil {
			return false, err
		}
		return false, nil
	}

	placement, err := s.place()
	if err != nil {
		return false, err
	}
	spec.Placement = placement
	args := s.runArgs(spec)
	args = append(args[:4:4], append([]string{"--label", specLabel + "=" + key}, args[4:]...)...)
	if _, err := s.call(ctx, args...); err != nil {
		return false, err
	}
	return true, nil
}

// specLabel is the label on a tools member that holds specKey of the run that made it.
const specLabel = "crate.spec"

// specKey is a short hash of a member's run arguments: two runs with the same key make the same member.
func specKey(args []string) string {
	sum := sha256.Sum256([]byte(strings.Join(args, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// setup runs the [tools] setup as node, in the checkout's root, its output to the caller.
func (s *System) setup(ctx context.Context, command string) error {
	out, err := s.call(ctx, "exec", "--workdir", s.spec.Checkout, s.spec.Name+"-tools", "sh", "-c", command)
	if ctx.Err() != nil {
		return fmt.Errorf("up: ran past its limit at setup: %w", ctx.Err())
	}
	if err != nil {
		return fault.Own(fmt.Errorf("setup: %s: %w", strings.TrimSpace(out), err))
	}
	return nil
}

// read is the checkout's declaration and its rendered services, refused before anything starts.
func (s *System) read() (declaration.Declaration, []Service, error) {
	data, err := os.ReadFile(filepath.Join(s.spec.Checkout, declaration.File))
	if errors.Is(err, os.ErrNotExist) {
		return declaration.Declaration{}, nil, nil
	}
	if err != nil {
		return declaration.Declaration{}, nil, err
	}
	decl, err := declaration.Parse(data)
	if err != nil {
		return declaration.Declaration{}, nil, fault.Change(err)
	}
	if decl.Services == "" {
		return decl, nil, nil
	}
	services, err := os.ReadFile(filepath.Join(s.spec.Checkout, decl.Services))
	if err != nil {
		return declaration.Declaration{}, nil, fault.Change(fmt.Errorf("services file %s: %w", decl.Services, err))
	}
	rendered, err := ServicesOf(services, s.spec.Name)
	if err != nil {
		return declaration.Declaration{}, nil, fault.Change(err)
	}
	return decl, rendered, nil
}

// out is where the system's steps and failures go.
func (s *System) out() io.Writer {
	if s.spec.Out == nil {
		return io.Discard
	}
	return s.spec.Out
}

// within says dir is root or below it.
func within(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
