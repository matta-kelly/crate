// Package member makes every member of every system from one spec: the image, the user, the mounts, the
// volumes, the env, the aliases, the network, the placement, the command, and the limits. Every member runs with the
// capabilities dropped but Caps, and with no new privileges (confine.go). One preset: Tools.
package member

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/matta-kelly/crate/internal/machine"
)

// Mount is a host folder at the same path inside, read-only or not.
type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
}

// Volume is a named volume at a path inside: the member's own (owned by its user), or with Overlay its lower layer,
// read as it is, with what the member writes kept apart and gone with the member.
type Volume struct {
	Name    string
	Path    string
	Overlay bool
}

// Spec is one member of one system. A field it does not set is the preset's or the image's.
type Spec struct {
	Name      string
	Image     string
	User      string
	Userns    string
	Command   []string
	Env       []string
	Mounts    []Mount
	Volumes   []Volume
	Aliases   []string
	Network   string
	Placement machine.Placement
	CPUs      string
	Memory    string
	Pids      int      // the most tasks it may have; 0 for the engine's own limit
	Labels    []string // as podman's flags
	Once      bool     // runs its command in the foreground, and is removed when it ends
}

// ToolsOptions is what a tools member is made from.
type ToolsOptions struct {
	System    string
	Root      string
	Image     string
	Folders   []string
	Env       map[string]string
	Placement machine.Placement
	Memory    string // its memory limit, in bytes (Memory); "" for none
}

// DefaultFolder is the tools member's volume, and the dev server's, when [tools] volumes is absent.
const DefaultFolder = "node_modules"

// Tools makes the tools member of a system: the dev image, the checkout at its host path, container root (the account
// itself on the host), HOME, the checkout's volumes and its [tools] env, and the limits of a container of crate's: Pids
// tasks and the memory the caller gives it. It has no CPU limit of its own: the system's slice orders the CPU.
func Tools(o ToolsOptions) Spec {
	folders := o.Folders
	if len(folders) == 0 {
		folders = []string{DefaultFolder}
	}
	volumes := make([]Volume, len(folders))
	for i, folder := range folders {
		volumes[i] = Volume{Name: VolumeName(o.System, folder), Path: filepath.Join(o.Root, folder)}
	}
	env := []string{"HOME=/home/node"}
	keys := make([]string, 0, len(o.Env))
	for key := range o.Env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		env = append(env, key+"="+o.Env[key])
	}
	return Spec{
		Name:      o.System + "-tools",
		Image:     o.Image,
		User:      "0:0",
		Pids:      Pids,
		Memory:    o.Memory,
		Command:   []string{"sleep", "infinity"},
		Env:       env,
		Mounts:    []Mount{{Source: o.Root, Target: o.Root}},
		Volumes:   volumes,
		Aliases:   []string{o.System + "-tools"},
		Network:   o.System,
		Placement: o.Placement,
	}
}

// VolumeName is <system>-<slug>, the slug the folder with its leading dots taken away and each character
// not a-z or 0-9 made -.
func VolumeName(system, folder string) string {
	folder = strings.TrimLeft(folder, ".")
	var slug strings.Builder
	for _, r := range folder {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			slug.WriteRune(r)
		} else {
			slug.WriteByte('-')
		}
	}
	return system + "-" + slug.String()
}
