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

	"github.com/matta-kelly/crate/internal/change"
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
// folder that holds crate.toml. Out is where the steps and failures go.
type Spec struct {
	Kind        string
	Name        string
	Checkout    string
	Mounts      []Mount
	Env         []string
	Pass        []string // names the dev server takes from the caller's env by name alone (crate up -e); nil for none
	Out         io.Writer
	Router      Router            // the machine's router, of a person's workspace and an attempt
	Command     bool              // Level is for a command, which an app that does not run well does not hold back
	NoSetup     bool              // Level leaves out a setup that has not passed, and what comes after it
	Image       string            // the tools member's image when the caller has one; "" for the repo's dev image
	Record      *record.Run       // the run that records Hold's, Image's and Up's steps; nil for none
	Annotations map[string]string // each built app's image annotations (ship.Annotations); nil for none
	// Apps names the apps a check and postsubmit build and play; a workspace and an attempt run each app's dev server
	Apps []string
}

// System is a system of one name on one machine.
type System struct {
	m                     machine.Machine
	spec                  Spec
	image                 string
	held                  *change.Held      // the name of a check, from its Hold to its Remove
	release               func()            // lets go of the place on the machine that turn took
	clean                 bool              // the check before this one took all it left with it (Hold)
	kept                  string            // the setup note that a check's volumes are kept by (bases)
	placed                machine.Placement // the system's slice, from its last place; "" before it or on a machine that places nothing
	remote                func() bool       // whether podman is a client of a remote engine; engineRemote when nil
	known                 []Thing           // what podman keeps, when the caller has just asked (Same)
	skipped               bool              // setup had not passed, and Level left it out (NoSetup)
	passed, again         string            // when names were passed now (up -e) with each, and when the services were asked for again
	engineKnown, engineIs bool              // the answer of engineRemote, kept by resolveEngine
	budget                *process.Budget   // the budget of waiting for a busy store of the run that made this system (Image, Up), kept for its down
	masked                []func()          // lets go of each Secret held as the run's (secrets.Hold)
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
		dir := fetchedDir(s.spec.Name)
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
