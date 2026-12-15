// Package router runs the machine's router, one Caddy container, and serves a workspace's routes.
package router

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/member"
	"github.com/matta-kelly/crate/internal/process"
)

// image is the router's pinned Caddy, the copy's image.
const image = "docker.io/library/caddy:2.10"

// remakeFailed is the router's mark that a remake left no router, so the next make says so once.
const remakeFailed = "remake-failed"

// caddyfile is the router's Caddyfile, the copy's: every route file imported into one site, and the 404 after.
const caddyfile = `{
	admin localhost:2019
	auto_https off
}
:80 {
	import /etc/caddy/routes/*.caddy
	handle {
		respond "no such workspace" 404
	}
}
`

// Route is one of a workspace's routes: Name is the label under the workspace's name, Target is the network
// alias of the container that answers, and Port is the port on that container.
type Route struct {
	Name   string
	Target string
	Port   int
}

// Router is the machine's router: one container, made on demand.
type Router struct {
	m   machine.Machine
	own *config // set by NewAt; nil reads the environment
}

// DefaultPort is the host port the router serves on: 1024 or above, so rootless podman binds it with no change to
// the machine. A URL then carries it: http://<workspace>.localhost:8080.
const DefaultPort = 8080

// New is the router on the machine m. It reads its name, port and state folder from WORKSPACE_ROUTER,
// WORKSPACE_ROUTER_PORT and WORKSPACE_ROUTER_STATE.
func New(m machine.Machine) *Router { return &Router{m: m} }

// NewAt is the router named name, on the host's port, with its state in the folder state, whatever the
// environment says. A test runs its own router this way, beside the others.
func NewAt(m machine.Machine, name string, port int, state string) *Router {
	return &Router{m: m, own: &config{name: name, address: machine.DefaultRouterAddress, port: port, state: state}}
}

// config is what the router reads of the environment, the same the copy's workspace.sh reads.
type config struct {
	name    string
	address string // the host address it listens on: the machine file's [router] address
	domain  string // the name the node's proxy serves it at over HTTPS: the machine file's [router] domain, "" for none
	port    int
	state   string
}

func (r *Router) config() (config, error) {
	if r.own != nil {
		return *r.own, nil
	}
	address, domain, err := machine.RouterSettings()
	if err != nil {
		return config{}, err
	}
	c := config{name: "workspace-router", address: address, domain: domain, port: DefaultPort}
	if v := os.Getenv("WORKSPACE_ROUTER"); v != "" {
		c.name = v
	}
	if v := os.Getenv("WORKSPACE_ROUTER_PORT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			return config{}, fmt.Errorf("WORKSPACE_ROUTER_PORT is %q: expected a port number", v)
		}
		c.port = n
	}
	c.state = os.Getenv("WORKSPACE_ROUTER_STATE")
	if c.state == "" {
		base := os.Getenv("XDG_STATE_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return config{}, fmt.Errorf("the router's state folder: %w", err)
			}
			base = filepath.Join(home, ".local", "state")
		}
		c.state = filepath.Join(base, "workspace-router")
	}
	return c, nil
}

// Add serves workspace's routes on network, the first also at <workspace>.localhost, and, with a domain, at
// <workspace>.<domain>, each route also at <route>--<workspace>.<domain>. The same list changes nothing; another list
// replaces the old one.
func (r *Router) Add(workspace, network string, routes []Route) error {
	c, err := r.config()
	if err != nil {
		return err
	}
	if err := prepare(c); err != nil {
		return err
	}
	if err := r.ensure(c, network); err != nil {
		return err
	}
	path := filepath.Join(c.state, "routes", workspace+".caddy")
	body := []byte(render(workspace, c.domain, routes))
	old, readErr := os.ReadFile(path)
	if readErr == nil && bytes.Equal(old, body) {
		return nil
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		return err
	}
	if err := r.reload(c); err != nil {
		var restore error
		if readErr == nil {
			restore = os.WriteFile(path, old, 0o644)
		} else {
			restore = os.Remove(path)
		}
		return errors.Join(err, restore)
	}
	return nil
}

// Remove takes workspace's routes away and takes the router off network.
func (r *Router) Remove(workspace, network string) error {
	c, err := r.config()
	if err != nil {
		return err
	}
	path := filepath.Join(c.state, "routes", workspace+".caddy")
	switch err := os.Remove(path); {
	case err == nil:
		if err := r.reload(c); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if !r.exists(c.name) {
		return nil
	}
	networks, err := r.networks(c.name)
	if err != nil {
		return err
	}
	if slices.Contains(networks, network) {
		if _, err := r.podman("network", "disconnect", network, c.name); err != nil {
			return err
		}
	}
	return nil
}

// Within is the router's URL from inside a workspace it serves: its container's name on the workspace's network, at
// the port Caddy listens on there. A request to it with a workspace's host reaches that workspace's app.
func (r *Router) Within() (string, error) {
	c, err := r.config()
	if err != nil {
		return "", err
	}
	return "http://" + c.name, nil
}

// URLs is each of workspace's routes' URL, in order, the first route also at the workspace's own host. With a domain,
// they are the HTTPS names the node's proxy serves, as the router is not on the loopback; with none, the .localhost
// names at the router's port. A route file written before the domain was set has none of its names, so it gives none
// until the workspace's next up.
func (r *Router) URLs(workspace string) ([]string, error) {
	c, err := r.config()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(c.state, "routes", workspace+".caddy"))
	if err != nil {
		return nil, err
	}
	own := workspace + ".localhost"
	if c.domain != "" {
		own = workspace + "." + c.domain
	}
	var urls []string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[1] != "host" || !strings.HasPrefix(fields[0], "@") {
			continue
		}
		for _, host := range fields[2:] {
			switch {
			case c.domain != "" && (host == own || strings.HasSuffix(host, "--"+own)):
				urls = append(urls, "https://"+host)
			case c.domain == "" && (host == own || strings.HasSuffix(host, "."+own)):
				urls = append(urls, url(host, c.port))
			}
		}
	}
	return urls, nil
}

func url(host string, port int) string {
	if port == 80 {
		return "http://" + host
	}
	return "http://" + host + ":" + strconv.Itoa(port)
}

// prepare makes the state folder the copy expects: its three folders and its Caddyfile.
func prepare(c config) error {
	for _, dir := range []string{"routes", "data", "config"} {
		if err := os.MkdirAll(filepath.Join(c.state, dir), 0o755); err != nil {
			return err
		}
	}
	path := filepath.Join(c.state, "Caddyfile")
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, []byte(caddyfile), 0o644)
}

// ensure leaves the router made, started and on network. A router made otherwise, with a CPU limit (the copy's)
// or on another host port, is made again as this one, once, on every network the old one had joined.
func (r *Router) ensure(c config, network string) error {
	if _, err := r.podman("network", "exists", c.name); err != nil {
		if _, err := r.podman("network", "create", c.name); err != nil {
			return err
		}
	}
	if !r.exists(c.name) {
		if err := r.make(c, []string{c.name, network}); err != nil {
			return err
		}
		r.sayRemade(c)
		return nil
	}
	made, err := r.podman("inspect", c.name, "--format",
		"{{.HostConfig.NanoCpus}} {{range $p, $b := .HostConfig.PortBindings}}{{range $b}}{{.HostIP}}:{{.HostPort}}{{end}}{{end}}")
	if err != nil {
		return err
	}
	if strings.TrimSpace(made) != "0 "+c.address+":"+strconv.Itoa(c.port) {
		networks, err := r.networks(c.name)
		if err != nil {
			return err
		}
		if _, err := r.podman("rm", "-f", c.name); err != nil {
			return err
		}
		mark := filepath.Join(c.state, remakeFailed)
		if err := os.WriteFile(mark, nil, 0o644); err != nil {
			return err
		}
		if err := r.make(c, append(networks, network)); err != nil {
			return err
		}
		os.Remove(mark)
		return nil
	}
	if _, err := r.podman("start", c.name); err != nil {
		return err
	}
	networks, err := r.networks(c.name)
	if err != nil {
		return err
	}
	if !slices.Contains(networks, network) {
		if _, err := r.podman("network", "connect", network, c.name); err != nil {
			return err
		}
	}
	return nil
}

// sayRemade is the word after a make that followed a failed remake: once, then the mark is gone.
func (r *Router) sayRemade(c config) {
	mark := filepath.Join(c.state, remakeFailed)
	if _, err := os.Stat(mark); err != nil {
		return
	}
	os.Remove(mark)
	fmt.Fprintln(os.Stderr, "crate: the router was gone after a failed remake: made it again")
}

// make runs the router's container, placed through the machine and on every network, with the copy's port and
// mounts.
func (r *Router) make(c config, networks []string) error {
	placement, err := r.m.Place(machine.Work, machine.Router)
	if err != nil {
		return err
	}
	contain, err := member.Contain(member.RouterCaps)
	if err != nil {
		return err
	}
	args := append([]string{"run", "-d", "--name", c.name}, contain...)
	seen := map[string]bool{}
	for _, network := range networks {
		if network == "" || seen[network] {
			continue
		}
		seen[network] = true
		args = append(args, "--network", network)
	}
	if placement != "" {
		args = append(args, "--cgroup-parent", string(placement))
	}
	args = append(args, "-p", fmt.Sprintf("%s:%d:80", c.address, c.port))
	for _, mount := range []string{"Caddyfile:/etc/caddy/Caddyfile", "routes:/etc/caddy/routes", "data:/data", "config:/config"} {
		source, target, _ := strings.Cut(mount, ":")
		args = append(args, "-v", filepath.Join(c.state, source)+":"+target+":Z")
	}
	args = append(args, image)
	_, err = callIn(placement, "RouterPodman", limit.RouterPodman(), args...)
	return err
}

// reload asks the router to take its route files, and tries again until RouterReload passes.
func (r *Router) reload(c config) error {
	deadline := time.Now().Add(limit.RouterReload())
	for {
		_, err := call("RouterReload", limit.RouterReload(),
			"exec", c.name, "caddy", "reload", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile")
		if err == nil {
			return nil
		}
		if !time.Now().Before(deadline) {
			return err
		}
		wait := min(500*time.Millisecond, time.Until(deadline))
		time.Sleep(wait)
	}
}

// exists says whether the container is there, without failing when it is not.
func (r *Router) exists(name string) bool {
	_, err := r.podman("container", "exists", name)
	return err == nil
}

// networks is the networks the router has joined.
func (r *Router) networks(name string) ([]string, error) {
	out, err := r.podman("inspect", name, "--format",
		"{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}")
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

func (r *Router) podman(args ...string) (string, error) {
	return call("RouterPodman", limit.RouterPodman(), args...)
}

// call runs podman with a limit, and fails with podman's message, or with the limit's name when it passes.
func call(limitName string, timeout time.Duration, args ...string) (string, error) {
	return callIn("", limitName, timeout, args...)
}

// callIn is call in placement's slice, so what podman writes (the router image's pull) is the slice's.
func callIn(placement machine.Placement, limitName string, timeout time.Duration, args ...string) (string, error) {
	prog, argv, env := placement.Command("podman", args...)
	var stdout, stderr bytes.Buffer
	err := process.Run(context.Background(), process.Call{Prog: prog, Args: argv, Env: env, Limit: timeout,
		Stdout: &stdout, Stderr: &stderr})
	var failed *process.Error
	if errors.As(err, &failed) && failed.Limit > 0 {
		return stdout.String(), fmt.Errorf("podman %s: %s passed after %v",
			strings.Join(args, " "), limitName, timeout)
	}
	if err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return stdout.String(), fmt.Errorf("podman %s: %s", strings.Join(args, " "), message)
	}
	return stdout.String(), nil
}

// render is a workspace's route file: each route's hosts, the first route also at the workspace's own host. With a
// domain, each name has its twin there, in one label under the domain, so the proxy's one wildcard name covers it.
func render(workspace, domain string, routes []Route) string {
	var b strings.Builder
	for i, route := range routes {
		matcher := matcher(workspace, i)
		hosts := route.Name + "." + workspace + ".localhost"
		if domain != "" {
			hosts += " " + route.Name + "--" + workspace + "." + domain
		}
		if i == 0 {
			own := workspace + ".localhost"
			if domain != "" {
				own += " " + workspace + "." + domain
			}
			hosts = own + " " + hosts
		}
		fmt.Fprintf(&b, "%s host %s\nhandle %s {\n\treverse_proxy %s:%d\n}\n",
			matcher, hosts, matcher, route.Target, route.Port)
	}
	return b.String()
}

// matcher is a route's matcher name in the one site: the workspace's letters and digits, and the route's place.
func matcher(workspace string, i int) string {
	var b strings.Builder
	for _, r := range workspace {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return fmt.Sprintf("@%s_%d", b.String(), i)
}
