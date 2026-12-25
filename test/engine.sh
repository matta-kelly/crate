#!/usr/bin/env bash
# A podman engine of a test run's own: a store, networks and locks in one folder. So a run meets no workspace of this machine
# and no other run, waits for neither, and what it leaves goes with the folder. The images it starts from are those that
# test/images names, by their digests, in a store that only tests read; it can pull no other, so what a test says depends on
# the commit alone, and not on what this machine holds.
#   engine.sh new           makes one and prints its folder, whose bin/ goes first on PATH
#   engine.sh end <folder> [slice]  waits for the end of its input, then ends that engine and that slice, and no other. A
#                           run that holds the other end of a pipe is so cleaned up after however it ends, a KILL among them
set -eu
# A podman that is a client (podman-remote, CONTAINER_HOST) has only the engine at the other end, so "all" would be all the
# containers of whoever owns it. This makes and ends an engine of its own, and does neither through a client.
unset CONTAINER_HOST CONTAINER_CONNECTION
case ${1:-} in
new)
  if [ "$(podman info --format '{{.Host.ServiceIsRemote}}')" != false ]; then
    echo "engine.sh: podman here is a client of another engine: run the tests where podman itself runs" >&2
    exit 1
  fi
  # one store for each list, so a commit with another list has another. No engine writes it, and no prune of the user's
  # images knows it
  list=$(dirname "$(readlink -f "$0")")/images
  images=${XDG_CACHE_HOME:-$HOME/.cache}/crate/test-images/$(sha256sum <"$list" | cut -c1-16)
  mkdir -p "$images"
  (
    flock 9
    store=(env CONTAINERS_CONF=/dev/null podman --root "$images/store" --runroot "$images/run" --tmpdir "$images/tmp" --storage-driver overlay)
    mapfile -t names < <(sed '/^#/d; s/ /\n/' "$list")
    "${store[@]}" image inspect "${names[@]}" >/dev/null 2>&1 || while read -r name digest; do
      "${store[@]}" pull -q "$digest" && "${store[@]}" tag "$digest" "$name" || exit 1
    done < <(sed '/^#/d' "$list")
  ) 9>"$images/lock" >/dev/null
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
  for host in docker.io ghcr.io quay.io; do
    printf '[[registry]]\nprefix = "%s"\nlocation = "%s"\nblocked = true\n' "$host" "$host"
  done >"$dir/registries.conf"
  for tool in podman buildah; do
    real=$(command -v "$tool") || continue
    tmpdir="--tmpdir $dir/tmp"
    [ "$tool" = podman ] || tmpdir=
    cat >"$dir/bin/$tool" <<SH
#!/bin/sh
[ -z "\${CONTAINER_HOST:-}" ] || exec $real "\$@" # a remote engine is not this one
XDG_RUNTIME_DIR=$own CONTAINERS_CONF=$dir/containers.conf CONTAINERS_REGISTRIES_CONF=$dir/registries.conf exec $real --root $dir/store --runroot $dir/run $tmpdir \
--storage-driver overlay --storage-opt additionalimagestore=$images/store "\$@"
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
  # "all" is said to this engine only: its store is the folder's, or nothing is removed
  if [ "$("$dir/bin/podman" info --format '{{.Host.ServiceIsRemote}} {{.Store.GraphRoot}}' 2>/dev/null)" = "false $dir/store" ]; then
    "$dir/bin/podman" pod rm -f -a -t 0 >/dev/null 2>&1 || true
    "$dir/bin/podman" rm -f -a -v -t 0 >/dev/null 2>&1 || true
  fi
  [ -z "${3:-}" ] || systemctl --user stop "$3.slice" 2>/dev/null || true
  # what outlives its containers: the outside network of an engine whose podman was killed, and the pause process
  for pid in "$dir/run/networks/rootless-netns/rootless-netns-conn.pid" "$dir/user/libpod/tmp/pause.pid"; do
    [ ! -f "$pid" ] || kill "$(cat "$pid")" 2>/dev/null || true
  done
  podman unshare rm -rf "$(readlink "$dir/user")" "$dir"
  ;;
*) echo "engine.sh new | engine.sh end <folder> [slice]" >&2; exit 2 ;;
esac
