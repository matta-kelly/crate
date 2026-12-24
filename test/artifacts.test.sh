#!/usr/bin/env bash
# The tests of declared artifacts ([[artifacts]]), on real git, the real engine and a real registry (a local one, over
# plain HTTP): a check whose run makes a version builds the artifact with it, the release publishes it as
# <publish>:<version>, a node reads it by the OCI distribution API alone, and a run that makes no version builds nothing.
set -uo pipefail
umask 0002 # a umask that makes files group-writable: the artifact must not take it
root=${CRATE_ROOT:-$(dirname "$(dirname "$(readlink -f "$0")")")} # the install to test: the built layout
alpine=docker.io/library/alpine@sha256:0f49f331d9212aff11b932863be4eb01cdf962969aa86dab7d1ee21ac6f5f52b
tmp=$(mktemp -d)
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
export XDG_CONFIG_HOME=$tmp/config # the push login is the suite's own
# shellcheck source=test/lib.sh
. "$(dirname "$(readlink -f "$0")")/lib.sh"
trap sweep EXIT

serve_registry
mkdir -p "$XDG_CONFIG_HOME/crate" && echo '{"auths":{}}' >"$XDG_CONFIG_HOME/crate/push-auth.json"

accept='Accept: application/vnd.oci.image.manifest.v1+json'
tags() { curl -fs "http://$reg/v2/o/thing/tags/list" | jq -r '.tags // [] | sort | join(" ")'; }
manifest() { curl -fs -H "$accept" "http://$reg/v2/o/thing/manifests/$1"; }

# a repo on crate with versions, that declares one artifact, and a client in it
mkdir -p "$tmp/gh" && git init -q --bare -b main "$tmp/gh/repo.git"
"$root/bin/crate" init "$tmp/repo.git" "$tmp/gh/repo.git" >/dev/null
git init -q -b main "$tmp/client" && cd "$tmp/client" || exit 1
mkdir -p scripts release
cat >crate.toml <<TOML
crate = "5"
image = "$alpine"
name = "repo"
ship = "source"

[[artifacts]]
publish = "$reg/o/thing"
containerfile = "release/Containerfile"
TOML
# the program says its version; the build stage proves it says the one it was built with
cat >release/Containerfile <<CF
FROM $alpine AS build
ARG VERSION
COPY release/note /out/thing/note
RUN mkdir -p /out/thing/bin && printf '#!/bin/sh\necho %s\n' "\$VERSION" >/out/thing/bin/thing && chmod 0755 /out/thing/bin/thing \\
 && test "\$(/out/thing/bin/thing)" = "\$VERSION"
FROM scratch
COPY --from=build /out/ /
CF
echo one >release/note
printf '#!/bin/sh\ntrue\n' >scripts/check.sh && chmod +x scripts/check.sh
git add -A && git commit -qm "chore: start" && seed
git -C "$tmp/repo.git" tag v0.1.0 main

# a feat: the check builds the artifact as 0.1.1, and the release publishes it. The first version, v0.1.0, tagged
# by hand with no build, is built from its tag by the worker's start and published too
# Its build is one that a person has made too, whose image stays
echo two >release/note && git add -A && git commit -qm "feat: two"
mkdir "$tmp/same" && (umask 022 && git archive HEAD | tar -x -C "$tmp/same")
"$engine" build -q --no-hostname --build-arg VERSION=0.1.1 -f release/Containerfile -t localhost/persons:own "$tmp/same" >/dev/null
# own: the images that this engine holds itself, not those it reads from the machine's store
own() { "$engine" images --filter readonly=false --no-trunc --format "$1" | sort -u; }
person=$("$engine" image inspect --format '{{.Id}}' localhost/persons:own)
own '{{.Repository}}:{{.Tag}}' >"$tmp/names"
own '{{.ID}}' >"$tmp/ids"
out=$(land)
settle
# a build leaves what its earlier stages made, with no name, to the build cache and the machine's prune. What the last stage
# made, a COPY here, is the artifact's image
named=$(own '{{.Repository}}:{{.Tag}}' | comm -13 "$tmp/names" -)
last=$(own '{{.ID}}' | comm -13 "$tmp/ids" - | while read -r id; do "$engine" image history --no-trunc --format '{{.CreatedBy}}' "$id" | sed -n 1p; done | grep COPY)
if grep -q "Using cache" <<<"$out" && [ "$("$engine" image inspect --format '{{.Id}}' localhost/persons:own 2>/dev/null)" = "$person" ] &&
  [ -z "${named//<none>:<none>/}" ] && [ -z "$last" ]; then
  ok "an artifact's build leaves no image of its own, and takes no other away"
else not_ok "an artifact's build leaves no image of its own, and takes no other away" "named: $named last stage: $last persons: $person
$("$engine" images)
$out"; fi
log=$(cat "$tmp/repo.git/crate/artifacts/run.log" 2>&1)
if grep -q "crate: landed" <<<"$out" && grep -q "building $reg/o/thing 0.1.1" <<<"$out" && [ "$(tags)" = "0.1.0 0.1.1" ] &&
  grep -q "^thing 0.1.1 $reg/o/thing sha256:[0-9a-f]\{64\}$" <<<"$log"; then
  ok "a change that makes a version builds the artifact in the check, and the release publishes it with its pin line"
else not_ok "a change that makes a version builds the artifact in the check, and the release publishes it with its pin line" \
  "tags: $(tags); $out; $log"; fi

# a node's read: the manifest by the pinned digest, then its one layer, each proved by its digest
pin=$(grep "^thing 0.1.1 " <<<"$log" | awk '{print $4}')
m=$(manifest "$pin")
layer=$(jq -r '.layers[0].digest' <<<"$m")
mkdir -p "$tmp/node" && curl -fs "http://$reg/v2/o/thing/blobs/$layer" -o "$tmp/node/layer.tar.gz"
facts=$(printf '%s\n' "$(printf '%s' "$m" | sha256sum | cut -d' ' -f1)" "$(sha256sum "$tmp/node/layer.tar.gz" | cut -d' ' -f1)" \
  "$(jq -r '.artifactType, .layers[0].annotations["org.opencontainers.image.title"], .annotations["org.opencontainers.image.revision"]' <<<"$m")")
want=$(printf '%s\n' "${pin#sha256:}" "${layer#sha256:}" "application/vnd.thing.v1" "thing.tar.gz" "$(main_of "$tmp/repo.git")")
if [ "$facts" = "$want" ]; then ok "the artifact: its manifest and layer match their digests, with its type, title and commit"
else not_ok "the artifact: its manifest and layer match their digests, with its type, title and commit" "$facts"; fi

# its files are the build's: the program runs and says its version, 0755; the note is git's 0644 under a umask of 0002
tar -xzf "$tmp/node/layer.tar.gz" -C "$tmp/node"
facts=$(tar -tvzf "$tmp/node/layer.tar.gz" | awk '{print $1, $6}'; "$tmp/node/thing/bin/thing"; cat "$tmp/node/thing/note")
if [ "$facts" = $'-rwxr-xr-x thing/bin/thing\n-rw-r--r-- thing/note\n0.1.1\ntwo' ]; then
  ok "the artifact holds the build's files: the program runs and says its version"
else not_ok "the artifact holds the build's files: the program runs and says its version" "$facts"; fi

# a chore makes no version: no build, and nothing new published
echo note >other && git add -A && git commit -qm "chore: other" && out=$(land)
settle
if grep -q "crate: landed" <<<"$out" && ! grep -q "building $reg/o/thing" <<<"$out" && [ "$(tags)" = "0.1.0 0.1.1" ]; then
  ok "a change that makes no version builds nothing and publishes nothing"
else not_ok "a change that makes no version builds nothing and publishes nothing" "tags: $(tags); $out"; fi

# a recipe that fails refuses the change, which does not land
printf 'RUN false\n' >>release/Containerfile && git add -A && git commit -qm "fix: broken" && out=$(land)
if grep -q "crate: not landed" <<<"$out" && grep -q "the artifact $reg/o/thing did not build" <<<"$out"; then
  ok "an artifact that does not build refuses the change"
else not_ok "an artifact that does not build refuses the change" "$out"; fi
git reset -q --hard HEAD~1

# a version tagged with no kept build (one made before the artifact was declared) is built from its tag and published
git -C "$tmp/repo.git" tag v0.2.0 main
"$root/bin/crate" artifacts "$tmp/repo.git" >"$tmp/run.out" 2>&1
if [ "$(tags)" = "0.1.0 0.1.1 0.2.0" ] && grep -q "^thing 0.2.0 " "$tmp/run.out"; then
  ok "a version with no kept build is built from its tag and published"
else not_ok "a version with no kept build is built from its tag and published" "tags: $(tags); $(cat "$tmp/run.out")"; fi

echo "1..$n"
exit "$failed"
