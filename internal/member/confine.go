package member

import (
	"strconv"

	"github.com/matta-kelly/crate/internal/machine"
)

// A container crate runs as container root (the tools member, a smoke, an image's test, the router) is a root the host
// never gives more than the account itself: with no user namespace of its own, its uid 0 is the account's own uid, and its
// files are the account's. So crate takes from it what it does not need: every capability but Caps, a way to get more
// (no-new-privileges), more tasks than Pids, and more memory than the machine's line.

// Caps are the only capabilities such a container keeps. Each is here for a failure found by running the checks of the
// 14 repos with none (--cap-drop=all alone) and adding one at a time. With none, seven repos failed and seven passed:
//   - DAC_OVERRIDE: a root that is not the owner of a file or folder of the image's own, which belong to its user, uid
//     1000, cannot write it: git said "unable to access '/home/node/.config/git/ignore': Permission denied" (assembly),
//     go "failed to initialize build cache at /home/node/.cache/go-build: mkdir /home/node/.cache: permission denied"
//     (monkeydo), uv "failed to open file /opt/uv-cache/sdists-v11/.git: Permission denied" (stateball), npm "Log files
//     were not written due to an error writing to the directory: /opt/npm-cache/_logs" (the smoke of landl-ai-kit's dev
//     image; que-pasa's check also failed, after its tests passed), and the Shopify CLI "EACCES: permission denied, open
//     '/home/node/.config/shopify-cli-app-nodejs/config.json'" (sysmantic-shop-tools).
//   - SETFCAP: since Linux 5.12 a process writes the uid 0 line of a new user namespace's uid_map only with it, so
//     `unshare -r` said "write failed /proc/self/uid_map: Operation not permitted" (deeotee's shell tests).
//   - FOWNER: with DAC_OVERRIDE kept, pnpm reaches its chmod of a file the image's user owns, and the smoke of
//     publicpersona's dev image said "EPERM: operation not permitted, chmod '/tmp/smoke/node_modules/.pnpm/nanoid@3.3.20/
//     node_modules/nanoid/bin/nanoid.cjs'". It failed the same on a second run, and passed with FOWNER added.
//
// CHOWN, SETUID, SETGID, KILL, NET_BIND_SERVICE and the rest of podman's default set were not needed by any of the
// 14 repos' checks, so none is kept.
var Caps = []string{"DAC_OVERRIDE", "FOWNER", "SETFCAP"}

// RouterCaps are the capabilities of the workspace router, a Caddy container: its binary carries the file capability
// cap_net_bind_service, so with that one out of the bounding set the kernel refuses to run it ("exec container process
// `/usr/bin/caddy`: Operation not permitted"), and with it alone it runs. Its folders are the account's, so it needs no
// other.
var RouterCaps = []string{"NET_BIND_SERVICE"}

// Pids is the most tasks (processes and threads) one such container may have: 2048, podman's own default made
// explicit. The most a check of the 14 repos took, sampled every 2 s from the container's own cgroup, was 384 (the
// Playwright run of publicpersona's postsubmit), and 196 in the checks of the gate, so no check meets it and a fork
// bomb does.
const Pids = 2048

// Confine is the podman flags that take from a container all it does not need: every capability but caps (Caps for a
// container that runs a repo's code, RouterCaps for the router), and no new privileges.
func Confine(caps []string) []string {
	flags := []string{"--cap-drop=all"}
	for _, c := range caps {
		flags = append(flags, "--cap-add="+c)
	}
	return append(flags, "--security-opt=no-new-privileges")
}

// Memory is the memory limit in bytes of one such container, as podman reads it: the machine's line (machine.MemoryLine),
// 8 GiB on the seat, where the most a check of the 14 repos took was 1.9 GiB. crate.slice holds all of crate's work to
// the line with MemoryHigh, which slows and kills nothing, so the same line as one container's own limit is the ceiling
// that kills a runaway alone. A swap of the same size would let it pass the line, so there is none.
func Memory() (string, error) {
	bytes, err := machine.MemoryLine()
	if err != nil {
		return "", err
	}
	return strconv.FormatUint(bytes, 10), nil
}

// Contain is Confine and the limits as podman run flags, for a container that is no member of a system: a smoke, an
// image's test, the router.
func Contain(caps []string) ([]string, error) {
	memory, err := Memory()
	if err != nil {
		return nil, err
	}
	return append(Confine(caps), "--pids-limit="+strconv.Itoa(Pids), "--memory="+memory, "--memory-swap="+memory), nil
}
