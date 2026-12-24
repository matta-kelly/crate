#!/usr/bin/env bash
# A podman engine of a test run's own: a store, networks and locks in one folder, with this machine's images to read. So
# a run meets no workspace of this machine and no other run, waits for neither, and what it leaves goes with the folder.
#   engine.sh new           makes one and prints its folder, whose bin/ goes first on PATH
#   engine.sh end <folder> [slice]  waits for the end of its input, then ends that engine and that slice, and no other. A
#                           run that holds the other end of a pipe is so cleaned up after however it ends, a KILL among them
set -eu
case ${1:-} in
new)
  images=$(podman info --format '{{.Store.GraphRoot}}')
  dir=$(mktemp -d "${TMPDIR:-/tmp}/crate-engine-XXXXXX")
  trap '[ $? = 0 ] || "$0" end "$dir" </dev/null' EXIT
  mkdir "$dir/bin"
  # a runtime folder of its own gives the engine a mount namespace of its own, which ends with it. systemd stays the
  # user's: its sockets are linked, and not by a path, which an engine's network cannot see
  user=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
  own=$user/$(basename "$dir")
  mkdir -p "$own/systemd"
  ln "$user/bus" "$own/bus"
  ln "$user/systemd/private" "$own/systemd/private"
  ln -s "$own" "$dir/user"
  # podman names its locks in memory by the user, so an engine beside the user's own keeps them in files
  # a container has no keyring of its own here: the kernel lets a user have 200 of them, for the real workspaces too
  printf '[engine]\nlock_type = "file"\n[containers]\nkeyring = false\n' >"$dir/containers.conf"
  for tool in podman buildah; do
    real=$(command -v "$tool") || continue
    tmpdir="--tmpdir $dir/tmp"
    [ "$tool" = podman ] || tmpdir=
    cat >"$dir/bin/$tool" <<SH
#!/bin/sh
[ -z "\${CONTAINER_HOST:-}" ] || exec $real "\$@" # a remote engine is not this one
XDG_RUNTIME_DIR=$own CONTAINERS_CONF=$dir/containers.conf exec $real --root $dir/store --runroot $dir/run $tmpdir \
--storage-driver overlay --storage-opt additionalimagestore=$images "\$@"
SH
    chmod +x "$dir/bin/$tool"
  done
  # podman ends the outside network when nobody uses it, and makes it anew for the next. A podman that is killed then can
  # leave its DNS server in the network that ended, and no name is found from there on. A machine in use never gets to
  # nobody, so neither does this engine: the count of users starts high, and the network ends with the engine
  "$dir/bin/podman" unshare --rootless-netns sh -c "printf 1000 >$dir/run/networks/rootless-netns/ref-count"
  echo "$dir"
  ;;
end)
  dir=${2:?the folder of the engine}
  [ -f "$dir/containers.conf" ] && [ -x "$dir/bin/podman" ] || { echo "engine.sh: $dir is no engine of a test run" >&2; exit 1; }
  trap '' INT TERM HUP
  PATH=${PATH#"$dir/bin:"} # the folder is removed by the user's podman, not by its own
  cat >/dev/null
  "$dir/bin/podman" pod rm -f -a -t 0 >/dev/null 2>&1 || true
  "$dir/bin/podman" rm -f -a -v -t 0 >/dev/null 2>&1 || true
  [ -z "${3:-}" ] || systemctl --user stop "$3.slice" 2>/dev/null || true
  # what outlives its containers: the outside network of an engine whose podman was killed, and the pause process
  for pid in "$dir/run/networks/rootless-netns/rootless-netns-conn.pid" "$dir/user/libpod/tmp/pause.pid"; do
    [ ! -f "$pid" ] || kill "$(cat "$pid")" 2>/dev/null || true
  done
  podman unshare rm -rf "$(readlink "$dir/user")" "$dir"
  ;;
*) echo "engine.sh new | engine.sh end <folder> [slice]" >&2; exit 2 ;;
esac
