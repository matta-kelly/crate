package system

// runArgs is the one place a member becomes a podman run. The Check promises the member's spec carries its own CPU
// and memory limit, and that Tools sets none of them.

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/matta-kelly/crate/internal/member"
)

func TestRunArgsCarryTheMembersLimits(t *testing.T) {
	s := &System{remote: func() bool { return false }}
	full := member.Spec{
		Name:      "stateball-stateball-app",
		Image:     "stateball:1",
		Network:   "stateball-stateball",
		Aliases:   []string{"stateball-stateball-app"},
		User:      "1000:1000",
		Userns:    "keep-id:uid=1000,gid=1000",
		Command:   []string{"serve"},
		Env:       []string{"A=B"},
		Mounts:    []member.Mount{{Source: "/data", Target: "/data", ReadOnly: true}},
		Volumes:   []member.Volume{{Name: "v", Path: "/v"}},
		Placement: "crate-check-1.slice",
		CPUs:      "3",
		Memory:    "2G",
	}
	tools := member.Tools(member.ToolsOptions{System: "stateball-stateball", Root: "/r", Image: "dev:1", Memory: "8589934592"})

	rows := []struct {
		name string
		spec member.Spec
		want [][]string
		not  []string
	}{
		{
			name: "a member with its limits",
			spec: full,
			want: [][]string{
				{"--cpus", "3"},
				{"--memory", "2G"},
				{"--cgroup-parent", "crate-check-1.slice"},
			},
		},
		{
			name: "the tools member is confined, and has no CPU limit and no user namespace",
			spec: tools,
			want: [][]string{
				{"--user", "0:0"},
				{"--network", "stateball-stateball"},
				{"--network-alias", "stateball-stateball-tools"},
				{"--pids-limit", "2048"},
				{"--memory", "8589934592", "--memory-swap", "8589934592"},
				{"--security-opt=no-new-privileges"},
				{"--cap-drop=all"},
			},
			not: []string{"--cpus", "--userns"},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			args := s.runArgs(row.spec)
			for _, want := range row.want {
				if !hasRunArgs(args, want...) {
					t.Errorf("runArgs: expected %v, got %v", want, args)
				}
			}
			for _, not := range row.not {
				if slices.Contains(args, not) || hasPrefix(args, not+"=") {
					t.Errorf("runArgs: expected no %s, got %v", not, args)
				}
			}
		})
	}
}

// A member with no slice runs under cgroupfs on a local engine. podman-remote refuses that flag, so a remote
// engine's run has none.
func TestRunArgsSetTheCgroupManagerOnlyOnALocalEngine(t *testing.T) {
	spec := member.Spec{Name: "a", Image: "i"}
	local := (&System{remote: func() bool { return false }}).runArgs(spec)
	if !slices.Contains(local, "--cgroup-manager=cgroupfs") {
		t.Errorf("runArgs on a local engine: expected --cgroup-manager=cgroupfs, got %v", local)
	}
	remote := (&System{remote: func() bool { return true }}).runArgs(spec)
	if hasPrefix(remote, "--cgroup-manager") {
		t.Errorf("runArgs on a remote engine: expected no --cgroup-manager, got %v", remote)
	}
}

// hasRunArgs says args holds the flag run and its values as consecutive words.
func hasRunArgs(args []string, run ...string) bool {
	if len(run) == 0 {
		return false
	}
	for i := 0; i+len(run) <= len(args); i++ {
		if slices.Equal(args[i:i+len(run)], run) {
			return true
		}
	}
	return false
}

func hasPrefix(args []string, prefix string) bool {
	for _, arg := range args {
		if len(arg) >= len(prefix) && arg[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// A volume is the member's own (:U) or an overlay (:O); a member that runs once is removed when it ends (--rm), and
// is not detached.
func TestRunArgsMountAnOverlayAndRunAOneOff(t *testing.T) {
	s := &System{remote: func() bool { return false }}
	spec := member.Spec{Name: "x-prime", Image: "dev:1", Once: true,
		Volumes: []member.Volume{{Name: "own", Path: "/r/own"}, {Name: "base", Path: "/r/base", Overlay: true}}}
	args := s.runArgs(spec)
	for _, want := range [][]string{{"run", "--rm", "--name", "x-prime"}, {"-v", "own:/r/own:U"}, {"-v", "base:/r/base:O"}} {
		if !hasRunArgs(args, want...) {
			t.Errorf("runArgs: expected %v, got %v", want, args)
		}
	}
	if slices.Contains(args, "-d") {
		t.Errorf("runArgs: expected a one-off in the foreground, got %v", args)
	}
}

// The podman calls that write the store, or start what does, run in the system's slice: a pull, a build, a
// container's run or create, and a kube play. An ask, a stop or a removal runs as it is.
func TestTheCallsThatWriteTheStoreRunInTheSlice(t *testing.T) {
	for _, row := range []struct {
		args   []string
		writes bool
	}{
		{[]string{"pull", "docker.io/library/alpine"}, true},
		{[]string{"build", "-f", "Containerfile", "."}, true},
		{[]string{"run", "-d", "--name", "a", "alpine"}, true},
		{[]string{"create", "--name", "a", "alpine"}, true},
		{[]string{"kube", "play", "pod.yaml"}, true},
		{[]string{"kube", "down", "pod.yaml"}, false},
		{[]string{"rm", "-f", "a"}, false},
		{[]string{"image", "rm", "a"}, false},
		{[]string{"inspect", "a"}, false},
		{[]string{"exec", "a", "true"}, false},
		{[]string{"start", "a"}, false},
		{nil, false},
	} {
		if got := writes(row.args); got != row.writes {
			t.Errorf("podman %v: expected writes %v, got %v", row.args, row.writes, got)
		}
	}
}

// The dev server's container is confined as the tools member is: every capability dropped but the same few, and no
// escalation. Its securityContext is crate's, since the dev server runs the checkout and not the built image.
func TestTheDevContainerIsConfinedLikeTheToolsMember(t *testing.T) {
	var c yaml.Node
	if err := yaml.Unmarshal([]byte("name: web\nsecurityContext: {privileged: true}\n"), &c); err != nil {
		t.Fatal(err)
	}
	devContainer(c.Content[0], &Dev{Image: "dev:1", Checkout: "/r"})
	out, err := yaml.Marshal(&c)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{"runAsUser: 0", "allowPrivilegeEscalation: false", "drop:", "- ALL", "- DAC_OVERRIDE", "- FOWNER", "- SETFCAP"} {
		if !strings.Contains(text, want) {
			t.Errorf("the dev container: expected %q, got\n%s", want, text)
		}
	}
	if strings.Contains(text, "privileged") {
		t.Errorf("the dev container: expected the definition's own securityContext replaced, got\n%s", text)
	}
}
