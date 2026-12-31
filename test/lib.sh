# shellcheck shell=bash disable=SC2034 # failed is the suite's: it exits with it
# What crate's shell suites share: the TAP lines, a repo's first main, and a land through its merge queue.
# A suite sets tmp (its folder) before it sources this, traps sweep on its exit, and exits with $failed. It gets a podman
# engine of its own (engine.sh) as $engine and first on PATH, so suites run side by side; one that needs none sets
# engine=none.
: "${tmp:?a suite sets tmp}"
engines=$(dirname "${BASH_SOURCE[0]}")/engine.sh
if [ "${engine:-}" != none ]; then
  engine=podman
  engine_dir=$("$engines" new) || exit 1
  PATH=$engine_dir/bin:$PATH
fi
# just_on <base>: the image $just, of base, an alpine, with this machine's just and the libraries that it loads
just_on() {
  local program
  just=localhost/crate-test/just
  program=$(command -v just) && mkdir "$tmp.just" && ldd "$program" | grep -o '/[^ ]*' | xargs cp -L --parents -t "$tmp.just" "$program" || exit 1
  printf 'FROM %s\nCOPY . /\n' "$1" | "$engine" build -q -t "$just" -f - "$tmp.just" >/dev/null || exit 1
  rm -r "$tmp.just"
}
# four: a justfile whose test is the script on stdin, and whose format, lint and types have nothing to say
four() { { printf 'format:\nlint:\ntypes:\ntest:\n    #!/bin/sh\n' && sed 's/^/    /'; } >justfile; }
export CRATE_SLICE=crate-test-$$ # its slice is its own too
export XDG_STATE_HOME="$tmp/.state" # crate's machine state is the suite's own; setup's rm of $tmp/* keeps it
export CRATE_JOURNAL=off # the suite's repos are not the server's: their record stays out of the journal
export CRATE_EVENTS="$tmp/.events" # nor their events: a watcher of the real ones would start on a test's publish
export CRATE_LOGS="$tmp.logs" # the logs' root is the suite's own too (dazoo makes /var/log/crate on a node); beside tmp, so a setup that clears tmp keeps it
mkdir -p "$CRATE_LOGS"
export CRATE_MACHINE="$tmp.machine.toml" # and its machine file: what this machine's says is no part of a test
printf '[count]\ncheck = 2\nattempt = 2\n' >"$CRATE_MACHINE"

failed=0
n=0

ok() {
  n=$((n + 1))
  echo "ok $n - $1"
}
not_ok() {
  n=$((n + 1))
  failed=1
  echo "not ok $n - $1"
  [ -z "${2:-}" ] || while IFS= read -r line; do echo "#   $line"; done <<<"$2"
}

main_of() { git -C "$1" rev-parse --verify -q refs/heads/main || echo none; }

# seed: the client's main is the bare repo's first main, as crate apply seeds it from GitHub: no push makes main.
seed() { git -C "$tmp/repo.git" fetch -q "$tmp/client" main:main; }

# land: HEAD into the queue, waiting for its verdict; prints the push's output. A land moves the client to main, as
# git land does, since main may hold the change as new commits.
land() {
  local out
  out=$(git push "$tmp/repo.git" "HEAD:refs/queue/$(git rev-parse HEAD)" 2>&1)
  if grep -q "crate: landed" <<<"$out"; then
    git fetch -q "$tmp/repo.git" main && git reset -q --keep FETCH_HEAD
  fi
  echo "$out"
}

# queue: HEAD into the queue with -o crate.wait=no, so the push returns once it is queued; prints its output.
queue() { git push -o crate.wait=no "$tmp/repo.git" "HEAD:refs/queue/$(git rev-parse HEAD)" 2>&1; }

# settle: wait, a minute at most, until the repo's worker, publish and cache are done: three looks in a row, a
# fifth of a second apart, find none, since one look can miss a process as it hands over to the next. One still
# running after the minute says so, so a case that then fails is read as slow, not wrong.
settle() {
  local quiet=0
  for _ in $(seq 1 300); do
    if pgrep -f "crate (queue|ship|cache|images|artifacts|npm) $tmp/repo.git" >/dev/null; then quiet=0; else quiet=$((quiet + 1)); fi
    [ "$quiet" -lt 3 ] || return 0
    sleep 0.2
  done
  echo "# settle: crate's worker, publish or cache still runs after a minute: $(pgrep -fa "crate (queue|ship|cache|images|artifacts|npm) $tmp/repo.git" | head -3)"
}

registry=docker.io/library/registry@sha256:46faa9a1ae6813194b53921a370f2f4f8c5e1aae228a89bceafef5847a6a3278
# serve_registry: a registry over plain HTTP on the suite's engine, at $reg.
serve_registry() {
  "$engine" run -d --name registry -p 127.0.0.1::5000 "$registry" >/dev/null
  reg=localhost:$("$engine" port registry 5000/tcp | sed 's/.*://')
  for _ in $(seq 1 50); do curl -fs "http://$reg/v2/" >/dev/null && break; sleep 0.2; done
}

# sweep: the suite's workers, its engine with all that is on it, its slice and its folders.
sweep() {
  pkill -f "crate (queue|ship|cache|images|artifacts|npm) $tmp" 2>/dev/null
  if [ "$engine" = none ]; then systemctl --user stop "$CRATE_SLICE.slice" 2>/dev/null
  else "$engines" end "$engine_dir" "$CRATE_SLICE" </dev/null; fi
  rm -rf "$tmp" "$tmp.logs" "$tmp.machine.toml"
}
