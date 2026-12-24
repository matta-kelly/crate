package system

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
	"go.yaml.in/yaml/v3"
)

// A service that runs is not yet one that answers: a database makes itself first. What asks a service, setup and the
// command, comes after its ports listen. They are those that a container's definition declares, else those its image exposes.
// Whether a port listens is read from the kernel's list for the container's network, so no image needs a tool for it.

// listens waits, within limit.Listen, until the service listens on each of its ports. It holds nobody back for longer, and
// fails nobody: an image may expose a port that it does not serve.
func (s *System) listens(ctx context.Context, service Service) error {
	ports, first, err := portsOf(ctx, service)
	if err != nil {
		return err
	}
	if os.Getenv("CONTAINER_HOST") != "" { // its processes are another machine's
		fmt.Fprintf(s.out(), "crate: nothing waits for the service %s to start: podman runs on another machine\n", service.Alias)
		return nil
	}
	if len(ports) == 0 {
		fmt.Fprintf(s.out(), "crate: nothing waits for the service %s to start: it declares no port, and its image exposes none\n", service.Alias)
		return nil
	}
	ended := 0
	for deadline := time.Now().Add(limit.Listen()); ; time.Sleep(50 * time.Millisecond) {
		pid, err := lookup(ctx, "container", "inspect", "--format", "{{.State.Pid}}", first) // it may have been started again
		if err != nil {
			return err
		}
		if pid == "0" {
			ended++
		}
		if ended == 3 { // podman may be starting it again at the first
			fmt.Fprintf(s.out(), "crate: the service %s has ended, and nothing waits for it. Its last output:\n%s\n", service.Alias, lastOutput(first))
			return nil
		}
		for open := listening(pid); open != nil && ctx.Err() == nil && time.Now().Before(deadline); open = listening(pid) {
			ports = slices.DeleteFunc(ports, func(port int) bool { return slices.Contains(open, port) })
			if len(ports) == 0 {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		if ctx.Err() != nil {
			return fmt.Errorf("up: ran past its limit at the service %s: %w", service.Alias, ctx.Err())
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(s.out(), "crate: the service %s does not listen on port %s after %s, and crate goes on. If it never does, name the ports it has in the services file (containerPort)\n",
				service.Alias, strings.Trim(fmt.Sprint(ports), "[]"), limit.Listen())
			return nil
		}
	}
}

// portsOf is the TCP ports a service is to listen on, and the first of its containers, by which its network is known.
func portsOf(ctx context.Context, service Service) (ports []int, first string, err error) {
	var pod struct {
		Spec struct {
			Containers []struct {
				Name  string `yaml:"name"`
				Ports []struct {
					Port     int    `yaml:"containerPort"`
					Protocol string `yaml:"protocol"`
				} `yaml:"ports"`
			} `yaml:"containers"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal([]byte(service.Document), &pod); err != nil {
		return nil, "", err
	}
	for i, c := range pod.Spec.Containers {
		name := service.Name + "-" + c.Name
		if i == 0 {
			first = name
		}
		for _, p := range c.Ports {
			if p.Protocol == "" || p.Protocol == "TCP" {
				ports = append(ports, p.Port)
			}
		}
		if len(c.Ports) > 0 {
			continue
		}
		image, err := lookup(ctx, "container", "inspect", "--format", "{{.Image}}", name)
		if err != nil {
			return nil, "", err
		}
		text, err := lookup(ctx, "image", "inspect", "--format", "{{json .Config.ExposedPorts}}", image)
		if err != nil {
			return nil, "", err
		}
		exposed := map[string]any{}
		_ = json.Unmarshal([]byte(text), &exposed) // no list is none
		for port := range exposed {
			if number, protocol, _ := strings.Cut(port, "/"); protocol == "" || protocol == "tcp" {
				if n, err := strconv.Atoi(number); err == nil {
					ports = append(ports, n)
				}
			}
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports), first, nil
}

// listening is the TCP ports that something in the network of a process listens on for others, not on its loopback alone:
// some databases do that while they make themselves. It is nil when the process is not there.
func listening(pid string) []int {
	ports := []int{}
	for _, list := range []string{"tcp", "tcp6"} {
		text, err := os.ReadFile("/proc/" + pid + "/net/" + list)
		if err != nil && list == "tcp" {
			return nil
		}
		for line := range strings.Lines(string(text)) { // its number, the local address, the other one, the state
			f := strings.Fields(line)
			if len(f) < 4 || f[3] != "0A" {
				continue
			}
			address, port, _ := strings.Cut(f[1], ":")
			if n, err := strconv.ParseInt(port, 16, 32); err == nil && !strings.HasSuffix(address, "0100007F") && address != "00000000000000000000000001000000" {
				ports = append(ports, int(n))
			}
		}
	}
	return ports
}
