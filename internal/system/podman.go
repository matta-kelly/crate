package system

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/member"
	"github.com/matta-kelly/crate/internal/process"
)

// place is the system's slice on its machine, kept for the podman calls that write the store (call).
func (s *System) place() (machine.Placement, error) {
	placement, err := s.m.Place(s.kind, s.spec.Name)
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
		return s.run(ctx, nil, prog, env, argv...)
	}
	return s.run(ctx, nil, "podman", nil, args...)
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

// run runs one program by the runner (internal/process), with a stdin or none, its output to the caller and its error naming
// the step.
func (s *System) run(ctx context.Context, stdin io.Reader, prog string, env []string, args ...string) (string, error) {
	text, err := process.Combined(ctx, process.Call{Name: prog + " " + strings.Join(args, " "), Prog: prog, Args: args, Env: env, Stdin: stdin})
	if text != "" {
		fmt.Fprintln(s.out(), text)
	}
	return text, err
}

// podman runs one podman, its output to out.
func podman(ctx context.Context, out io.Writer, args ...string) error {
	text, err := process.Combined(ctx, process.Call{Name: "podman " + strings.Join(args, " "), Prog: "podman", Args: args})
	if text != "" {
		fmt.Fprintln(out, text)
	}
	return err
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

func (s *System) running(ctx context.Context, name string) (bool, error) {
	out, err := lookup(ctx, "inspect", name, "--format", "{{.State.Running}}")
	if err != nil {
		return false, err
	}
	return out == "true", nil
}

// runArgs is one podman run of a member.
func runArgs(spec member.Spec) []string {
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

// playDocument plays a document with args, in the system's slice. podman reads it from its stdin: it may hold a secret, and a
// file of it would stay when crate is killed.
func (s *System) playDocument(ctx context.Context, text string, args []string) error {
	args = slices.Concat([]string{"kube", "play"}, args, []string{"-"})
	if s.placed == "" {
		_, err := s.run(ctx, strings.NewReader(text), "podman", nil, args...)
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
	return s.runBound(ctx, strings.NewReader(text), []string{"CONTAINERS_CONF_OVERRIDE=" + conf.Name()}, args...)
}

// startPod starts a pod that is there, in the same slice and limits that playDocument makes one in. What runs of it ends
// first when it is to begin again, and else stays as it is.
func (s *System) startPod(ctx context.Context, name string, again bool) error {
	if again { // a dev server has nothing to end well
		if _, err := s.call(ctx, "pod", "stop", "-t", "0", name); err != nil {
			return err
		}
	}
	if s.placed == "" {
		_, err := s.call(ctx, "pod", "start", name)
		return err
	}
	return s.runBound(ctx, nil, nil, "pod", "start", name)
}

// runBound runs a podman that starts a pod in a scope of the slice. podman puts no cgroup of its own on the pod's
// containers, so no limit of podman's reaches them: the scope's own does, for them together (the memory of crate.slice's
// line, and the tasks of a tools member).
func (s *System) runBound(ctx context.Context, stdin io.Reader, env []string, args ...string) error {
	memory, err := machine.MemoryLine()
	if err != nil {
		return err
	}
	prog, argv, own := s.placed.CommandBound(memory, member.Pids, "podman", args...)
	_, err = s.run(ctx, stdin, prog, append(own, env...), argv...)
	return err
}

// terminal says f is a terminal, so a command run in a member gets one.
func terminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
