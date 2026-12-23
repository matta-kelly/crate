package system

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/member"
	"github.com/matta-kelly/crate/internal/process"
)

var (
	remoteMu    sync.Mutex
	remoteKnown bool
	remoteIs    bool
)

// engineRemote says podman is a client of a remote engine (podman-remote, or CONTAINER_HOST), and whether it knows. The
// engine answers once, and crate keeps the answer; an ask that got none (a busy store that is not known yet within the
// caller's budget, or a podman that fails) is not kept and is not known: the next call asks again. The ask is made
// outside the lock, so no caller waits for another's ask.
func engineRemote(ctx context.Context) (remote, known bool) {
	if os.Getenv("CONTAINER_HOST") != "" {
		return true, true
	}
	remoteMu.Lock()
	remote, known = remoteIs, remoteKnown
	remoteMu.Unlock()
	if known {
		return remote, true
	}
	out, err := lookup(ctx, "info", "--format", "{{.Host.ServiceIsRemote}}")
	if err != nil {
		return false, false
	}
	remoteMu.Lock()
	remoteKnown, remoteIs = true, out == "true"
	remoteMu.Unlock()
	return out == "true", true
}

// resolveEngine asks whether the engine is remote, within ctx and its budget, and keeps the answer in the system, so
// the run arguments of an up (runArgs, which has no context) read it and never ask.
func (s *System) resolveEngine(ctx context.Context) {
	if s.remote != nil || s.engineKnown {
		return
	}
	s.engineIs, s.engineKnown = engineRemote(ctx)
}

// isRemote is the answer resolveEngine kept; a system that has none asks once, and an ask that got no answer says "not
// remote" for this call alone.
func (s *System) isRemote() bool {
	if s.remote != nil {
		return s.remote()
	}
	if s.engineKnown {
		return s.engineIs
	}
	remote, _ := engineRemote(process.Once(context.Background()))
	return remote
}

// place is the system's slice on its machine, kept for the podman calls that write the store (call).
func (s *System) place() (machine.Placement, error) {
	placement, err := s.m.Place(s.spec.Kind, s.spec.Name)
	if err != nil {
		return "", err
	}
	s.placed = placement
	return placement, nil
}

// call runs a podman command, its output to the caller, and one error that names it. A call that writes the store
// runs in the system's slice (writes), so podman's own work, a pull or a layer's unpack and commit, is the slice's.
func (s *System) call(ctx context.Context, args ...string) (string, error) {
	if writes(args) {
		prog, argv, env := s.placed.Command("podman", args...)
		return s.run(ctx, prog, env, argv...)
	}
	return s.run(ctx, "podman", nil, args...)
}

// writes says a podman call writes the store or starts what does: a pull, a build, a container's run or create, and
// a kube play.
func writes(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "pull", "build", "run", "create":
		return true
	case "kube":
		return len(args) > 1 && args[1] == "play"
	}
	return false
}

// run runs one program by the runner (internal/process), its output to the caller and its error naming the step.
func (s *System) run(ctx context.Context, prog string, env []string, args ...string) (string, error) {
	return s.runIn(ctx, nil, prog, env, args...)
}

// runIn is run with a stdin.
func (s *System) runIn(ctx context.Context, stdin io.Reader, prog string, env []string, args ...string) (string, error) {
	text, err := process.Combined(ctx, process.Call{Name: prog + " " + strings.Join(args, " "), Prog: prog, Args: args, Env: env, Stdin: stdin})
	if text != "" {
		fmt.Fprintln(s.out(), text)
	}
	return text, err
}

// ask runs a podman call that is no lookup of the store (a container's own health check), within limit.Podman, and gives
// its stdout. Its output is not the caller's.
func ask(ctx context.Context, args ...string) (string, error) {
	return process.Output(ctx, process.Call{Name: "podman " + strings.Join(args, " "), Prog: "podman", Args: args,
		Limit: limit.Podman()})
}

// lookup is a podman ask that only reads the store, and waits for a store that is busy (process.Await): a build's commit
// or an image's removal holds the lock, the ask passes limit.Podman, and it is asked again until ctx ends or the caller's
// budget of waiting (process.EnsureBudget) is spent. A busy store is no failure and no "no".
func lookup(ctx context.Context, args ...string) (string, error) {
	return process.Await(ctx, process.Call{Name: "podman " + strings.Join(args, " "), Prog: "podman", Args: args,
		Limit: limit.Podman()})
}

// exists is a podman lookup that exits 1 for no, and any other failure is an error.
func (s *System) exists(ctx context.Context, args ...string) (bool, error) {
	_, err := lookup(ctx, args...)
	if err == nil {
		return true, nil
	}
	if process.ExitCode(err) == 1 {
		return false, nil
	}
	return false, err
}

func (s *System) networkExists(ctx context.Context) (bool, error) {
	return s.exists(ctx, "network", "exists", s.spec.Name)
}

func (s *System) containerExists(ctx context.Context, name string) (bool, error) {
	return s.exists(ctx, "container", "exists", name)
}

func (s *System) podExists(ctx context.Context, name string) (bool, error) {
	return s.exists(ctx, "pod", "exists", name)
}

func (s *System) volumeExists(ctx context.Context, name string) (bool, error) {
	return s.exists(ctx, "volume", "exists", name)
}

func (s *System) running(ctx context.Context, name string) (bool, error) {
	out, err := lookup(ctx, "inspect", name, "--format", "{{.State.Running}}")
	if err != nil {
		return false, err
	}
	return out == "true", nil
}

// runArgs is one podman run of a member.
func (s *System) runArgs(spec member.Spec) []string {
	args := []string{"run", "-d", "--name", spec.Name}
	if spec.Once {
		args = []string{"run", "--rm", "--name", spec.Name}
	}
	args = append(args, spec.Labels...)
	if spec.Network != "" {
		args = append(args, "--network", spec.Network)
	}
	for _, alias := range spec.Aliases {
		args = append(args, "--network-alias", alias)
	}
	if spec.Userns != "" {
		args = append(args, "--userns="+spec.Userns)
	}
	if spec.User != "" {
		args = append(args, "--user", spec.User)
	}
	args = append(args, "--security-opt", "label=disable")
	args = append(args, member.Confine(member.Caps)...)
	if spec.Pids > 0 {
		args = append(args, "--pids-limit", strconv.Itoa(spec.Pids))
	}
	if spec.CPUs != "" {
		args = append(args, "--cpus", spec.CPUs)
	}
	if spec.Memory != "" {
		// swap is the same size, so the memory limit is a limit, with no swap beyond it
		args = append(args, "--memory", spec.Memory, "--memory-swap", spec.Memory)
	}
	if spec.Placement != "" {
		args = append(args, "--cgroup-parent", string(spec.Placement))
	} else if !s.isRemote() {
		// --cgroup-manager is the local engine's own flag: podman-remote refuses it, and the engine it reaches
		// keeps its own manager.
		args = append(args, "--cgroup-manager=cgroupfs")
	}
	for _, mount := range spec.Mounts {
		volume := mount.Source + ":" + mount.Target
		if mount.ReadOnly {
			volume += ":ro"
		}
		args = append(args, "-v", volume)
	}
	for _, volume := range spec.Volumes {
		mode := ":U"
		if volume.Overlay {
			mode = ":O"
		}
		args = append(args, "-v", volume.Name+":"+volume.Path+mode)
	}
	for _, env := range spec.Env {
		args = append(args, "-e", env)
	}
	args = append(args, spec.Image)
	return append(args, spec.Command...)
}

// playOne writes one service's document and plays it alone on the system's network.
func (s *System) playOne(ctx context.Context, service Service, placement machine.Placement) error {
	return s.playDocument(ctx, service.Document, []string{"--network", s.spec.Name + ":alias=" + service.Alias}, placement)
}

// playDocument plays a document with args, in placement. podman reads it from its stdin: it may hold a secret, and a file
// of it would stay when crate is killed.
func (s *System) playDocument(ctx context.Context, text string, args []string, placement machine.Placement) error {
	args = slices.Concat([]string{"kube", "play"}, args, []string{"-"})
	if placement == "" {
		_, err := s.runIn(ctx, strings.NewReader(text), "podman", nil, args...)
		return err
	}
	// The pods' containers stay in the scope, in the slice: podman makes no cgroup of its own for them.
	conf, err := os.CreateTemp("", "crate-containers-*.conf")
	if err != nil {
		return err
	}
	defer os.Remove(conf.Name())
	if _, err := conf.WriteString("[containers]\ncgroups = \"disabled\"\n"); err != nil {
		conf.Close()
		return err
	}
	if err := conf.Close(); err != nil {
		return err
	}
	// podman puts no cgroup of its own on them, so no limit of podman's reaches them: the scope's own does, for the pod's
	// containers together (the memory of crate.slice's line, and the tasks of a tools member)
	memory, err := machine.MemoryLine()
	if err != nil {
		return err
	}
	prog, argv, env := placement.CommandBound(memory, member.Pids, "podman", args...)
	_, err = s.runIn(ctx, strings.NewReader(text), prog, append(env, "CONTAINERS_CONF_OVERRIDE="+conf.Name()), argv...)
	return err
}

// startPod starts a pod that is there, in the same placement playOne makes one in. A running pod stays as it is.
func (s *System) startPod(ctx context.Context, name string, placement machine.Placement) error {
	if placement == "" {
		_, err := s.call(ctx, "pod", "start", name)
		return err
	}
	memory, err := machine.MemoryLine()
	if err != nil {
		return err
	}
	prog, argv, env := placement.CommandBound(memory, member.Pids, "podman", "pod", "start", name)
	_, err = s.run(ctx, prog, env, argv...)
	return err
}

// terminal says f is a terminal, so a command run in a member gets one.
func terminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
