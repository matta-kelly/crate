package system

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/member"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/secrets"
	"github.com/matta-kelly/crate/internal/ship"
)

// Router is the machine's router, as a person's workspace needs it for its apps' routes.
type Router interface {
	Add(workspace, network string, routes []router.Route) error
	Remove(workspace, network string) error
	Within() (string, error)
}

// shaped is one app of the repo, with its definition as this system renders it with no image and no dev server: its
// ports, its container and its secrets.
type shaped struct {
	app    declaration.App
	render Render
}

// appPod is an app's Pod on this system, <system>-<app>: also its built image's name and its alias beside <app>.
func (s *System) appPod(app string) string { return s.spec.Name + "-" + app }

// built says this kind runs the image that ships, not the dev server.
func (s *System) built() bool { return s.spec.Kind == Check || s.spec.Kind == Postsubmit }

// runs says this kind runs the app: a check and postsubmit the apps the caller names (Spec.Apps), each built; a
// person's workspace and an attempt each app's dev server.
func (s *System) runs(a declaration.App) bool {
	if s.built() {
		return slices.Contains(s.spec.Apps, a.Name)
	}
	return a.Command != ""
}

// shapes is each of the repo's apps as this system renders it, in the order crate.toml names them. An app whose
// definition does not render, and two apps that share a port's name (each is the label of a route), are the change's
// fault.
func (s *System) shapes(decl declaration.Declaration) ([]shaped, error) {
	var out []shaped
	owner := map[string]string{}
	for _, a := range decl.Apps {
		r, err := s.shape(a, "", nil)
		if err != nil {
			return nil, fault.Change(err)
		}
		for _, p := range r.Ports {
			if other, ok := owner[p.Name]; ok {
				return nil, fault.Change(fmt.Errorf("[[apps]] %s and %s both have a port named %s: a port's name is its route's, so each app of the repo names its own", other, a.Name, p.Name))
			}
			owner[p.Name] = a.Name
		}
		out = append(out, shaped{app: a, render: r})
	}
	return out, nil
}

// shape renders the app's definition for this system, with image in place of each :VERSION and, with dev, the
// workspace's change.
func (s *System) shape(a declaration.App, image string, dev *Dev) (Render, error) {
	definition, values, err := readDefinition(s.spec.Checkout, a.Folder)
	if err == nil {
		var r Render
		if r, err = render(definition, values, s.spec.Name, a.Name, image, dev); err == nil {
			// the Secrets crate mounts into this system's pods are secrets of its run: masked in its output until it is down
			s.release = append(s.release, secrets.Hold(r.Values...))
			return r, nil
		}
	}
	return Render{}, fmt.Errorf("[[apps]] %s: %w", a.Name, err)
}

// appEnv is what the tools member reaches the apps by: CRATE_APP_URL_<APP> for each app this kind runs that has a
// port, by its full name and its first port (a browser needs it: the alias alone is a top-level domain, which Chrome
// sends to https), and CRATE_ROUTER for a person's workspace with routes.
func (s *System) appEnv(apps []shaped) ([]string, error) {
	var env []string
	for _, sh := range apps {
		if s.runs(sh.app) && len(sh.render.Ports) > 0 {
			env = append(env, fmt.Sprintf("%s=http://%s:%d", URLEnv(sh.app.Name), s.appPod(sh.app.Name), sh.render.Ports[0].Port))
		}
	}
	routerEnv, err := s.routerEnv(apps)
	if err != nil || routerEnv == "" {
		return env, err
	}
	return append(env, routerEnv), nil
}

// URLEnv is the name of the env that holds an app's URL: CRATE_APP_URL_ and its name in upper case, each - a _.
func URLEnv(app string) string {
	return "CRATE_APP_URL_" + strings.ReplaceAll(strings.ToUpper(app), "-", "_")
}

// routerEnv is CRATE_ROUTER, the router's URL from inside the workspace, for a person's workspace with routes: the
// router is on its network, so a member reaches another workspace's app there by that workspace's host. "" for none.
func (s *System) routerEnv(apps []shaped) (string, error) {
	routed := slices.ContainsFunc(apps, func(sh shaped) bool { return s.runs(sh.app) && len(sh.render.Ports) > 0 })
	if s.spec.Kind != Work || s.spec.Router == nil || !routed {
		return "", nil
	}
	within, err := s.spec.Router.Within()
	if err != nil {
		return "", err
	}
	return "CRATE_ROUTER=" + within, nil
}

// apps makes each app this kind runs, as its own Pod, in the order crate.toml names them: the built image in a check
// and postsubmit, the dev server from the checkout in a person's workspace and an attempt (Dev). Each waits for its
// livenessProbe, as its health check; then a person's workspace gets the routes of every app's ports, the first
// app's first port also at the workspace's own host. podman refuses a definition whose deploy lacks a key it names,
// and names it.
func (s *System) apps(ctx context.Context, folders []string, apps []shaped) error {
	routerEnv, err := s.routerEnv(apps)
	if err != nil {
		return err
	}
	var routes []router.Route
	for _, sh := range apps {
		if !s.runs(sh.app) {
			continue
		}
		s.playedApps = appendApp(s.playedApps, sh.app)
		r, err := s.app(ctx, folders, sh, routerEnv)
		if err != nil {
			return err
		}
		for _, p := range r.Ports {
			routes = append(routes, router.Route{Name: p.Name, Target: s.appPod(sh.app.Name), Port: p.Port})
		}
	}
	return s.route(routes)
}

// app makes one app: its build in a check and postsubmit, its definition rendered for this system, and its play. A
// dev server takes routerEnv, the workspace's CRATE_ROUTER, when it has one.
func (s *System) app(ctx context.Context, folders []string, sh shaped, routerEnv string) (Render, error) {
	a := sh.app
	var image string
	var dev *Dev
	if s.built() {
		placement, err := s.place()
		if err != nil {
			return Render{}, err
		}
		if err := s.build(ctx, a, placement); err != nil {
			return Render{}, err
		}
		image = "localhost/" + s.appPod(a.Name)
	} else {
		dev = &Dev{Image: s.image, Checkout: s.spec.Checkout, Command: a.Command, Env: slices.Clone(s.spec.Env)}
		if len(folders) == 0 {
			folders = []string{member.DefaultFolder}
		}
		for _, folder := range folders {
			dev.Volumes = append(dev.Volumes, DevVolume{Name: member.VolumeName(s.spec.Name, folder), Path: filepath.Join(s.spec.Checkout, folder)})
		}
		for _, mount := range s.spec.Mounts {
			dev.Mounts = append(dev.Mounts, mount.Path)
		}
		// a name passed by up -e: its value from crate's env, into the play's file, never into argv
		for _, name := range s.spec.Pass {
			dev.Env = append(dev.Env, name+"="+os.Getenv(name))
		}
		if routerEnv != "" {
			dev.Env = append(dev.Env, routerEnv)
		}
	}
	r, err := s.shape(a, image, dev)
	if err != nil {
		return Render{}, fault.Change(err)
	}
	if s.built() && len(r.Ports) == 0 {
		return Render{}, fault.Change(fmt.Errorf("app: [[apps]] %s: the app's container in %s has no ports: a built app must say the port it serves", a.Name, DefinitionFile))
	}
	step := s.spec.Record.Step(record.App).For(a.Name)
	err = s.playApp(ctx, a.Name, r, dev != nil)
	step.End(err)
	return r, err
}

// playApp plays the rendered app unless its container runs already, and waits for its health. A dev server that takes
// names (up -e) is played again, as its env is set when it is made.
func (s *System) playApp(ctx context.Context, app string, r Render, dev bool) error {
	running, err := s.containerExists(ctx, r.Container)
	if err != nil {
		return err
	}
	if running {
		if running, err = s.running(ctx, r.Container); err != nil {
			return err
		}
	}
	if !running || len(s.spec.Pass) > 0 {
		if err := s.removeDefined(ctx, r.Pod, r.Secrets, nil); err != nil {
			return err
		}
		placement, err := s.place()
		if err != nil {
			return err
		}
		args := []string{"--network", s.spec.Name + ":alias=" + app + ",alias=" + s.appPod(app)}
		if err := s.playDocument(ctx, r.Document, args, placement); err != nil {
			return err
		}
	}
	if r.Health {
		return s.ready(ctx, r.Container)
	}
	return nil
}

// build makes the app's image from its Containerfile, in placement, within limit.Build.
func (s *System) build(ctx context.Context, a declaration.App, placement machine.Placement) (err error) {
	step := s.spec.Record.Step(record.Build).For(a.Name)
	defer func() { step.End(err) }()
	build := []string{"build", "-f", filepath.Join(s.spec.Checkout, a.Containerfile()), "-t", s.appPod(a.Name)}
	// the three annotations on the manifest, and the source label beside them (ship.ImageFlags)
	if len(s.spec.Annotations) > 0 {
		build = append(build, ship.ImageFlags(s.spec.Annotations, "")...)
	}
	if placement != "" {
		build = append(build, "--cgroup-parent="+string(placement))
	}
	build = append(build, s.spec.Checkout)
	buildCtx, cancel := context.WithTimeout(ctx, limit.Build())
	defer cancel()
	if _, err := s.call(buildCtx, build...); err != nil {
		return fault.Own(fmt.Errorf("app: the build of %s: %w", a.Containerfile(), err))
	}
	return nil
}

// KeepApp tags the app's built image as ref, so it outlives the system: a check's image, kept to be shipped once a
// green main holds it. The system's own name for it goes with the system, as before.
func (s *System) KeepApp(ctx context.Context, app, ref string) error {
	if _, err := s.call(ctx, "tag", s.appPod(app), ref); err != nil {
		return fmt.Errorf("app: the keep of %s's image as %s: %w", app, ref, err)
	}
	return nil
}

// route adds a person's workspace's routes to its apps, one per port, at each app's name on the network.
func (s *System) route(routes []router.Route) error {
	if s.spec.Kind != Work || s.spec.Router == nil || len(routes) == 0 {
		return nil
	}
	if err := s.spec.Router.Add(s.spec.Name, s.spec.Name, routes); err != nil {
		return fmt.Errorf("app: its routes: %w", err)
	}
	return nil
}

// ready runs the app's health command once a second until it passes, within limit.AppReady. crate runs it, not
// podman's timer, so it holds on every machine. An app that stops, or is not healthy in time, fails Up with its
// last lines of output.
func (s *System) ready(ctx context.Context, name string) error {
	deadline := time.Now().Add(limit.AppReady())
	why := fmt.Sprintf("it did not pass its health command within %s", limit.AppReady())
	for {
		if _, err := ask(ctx, "healthcheck", "run", name); err == nil {
			return nil
		}
		running, rerr := s.running(ctx, name)
		if rerr == nil && !running {
			why = "it stopped before it passed its health command"
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	return fault.Change(fmt.Errorf("app: %s: %s. Its last output:\n%s", name, why, lastOutput(name)))
}

// lastOutput is the last 20 lines of a container's output, stdout and stderr as one.
func lastOutput(name string) string {
	text, _ := process.Combined(context.Background(), process.Call{Name: "podman logs", Prog: "podman",
		Args: []string{"logs", "--tail", "20", name}, Limit: limit.Podman()})
	return text
}

// removeApps takes the routes away, then each app's Pod, the secrets its play made, the volumes of its claims (but those the caller
// keeps, as with the tools member's) and its built image, if they are
// there: the apps crate.toml names, and those this system played, so an app taken out of crate.toml goes too.
func (s *System) removeApps(ctx context.Context, apps []declaration.App, kept map[string]bool) error {
	if s.spec.Kind == Work && s.spec.Router != nil {
		if err := s.spec.Router.Remove(s.spec.Name, s.spec.Name); err != nil {
			return fmt.Errorf("down: the routes of %s are still there: %w", s.spec.Name, err)
		}
	}
	for _, a := range s.playedApps {
		apps = appendApp(apps, a)
	}
	for _, a := range apps {
		var secrets, claims []string
		if r, err := s.shape(a, "", nil); err == nil {
			secrets = r.Secrets
			// a claim's volume has the life of the workspace's own volumes: it goes with the down, and a volume the caller keeps stays
			for _, claim := range r.Claims {
				if !kept[claim] {
					claims = append(claims, claim)
				}
			}
		}
		if err := s.removeDefined(ctx, s.appPod(a.Name), secrets, claims); err != nil {
			return fmt.Errorf("down: %w", err)
		}
		image, err := s.exists(ctx, "image", "exists", s.appPod(a.Name))
		if err != nil {
			return err
		}
		if image {
			if _, err := s.call(ctx, "image", "rm", s.appPod(a.Name)); err != nil {
				return fmt.Errorf("down: the image %s is still there: %w", s.appPod(a.Name), err)
			}
		}
	}
	s.playedApps = nil
	return nil
}

// appendApp is apps with a, unless an app of its name is there.
func appendApp(apps []declaration.App, a declaration.App) []declaration.App {
	if slices.ContainsFunc(apps, func(b declaration.App) bool { return b.Name == a.Name }) {
		return apps
	}
	return append(apps, a)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
