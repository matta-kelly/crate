#!/usr/bin/env bash
# The tests of declared images ([[images]]), on real git, the real engine and a real registry (a local one, over plain
# HTTP): a check whose changes touch an image's inputs builds it, a green main publishes it under the build number of
# the last main that changed its inputs, and a change elsewhere publishes nothing.
set -uo pipefail
umask 0002 # a umask that makes files group-writable: the image must not take it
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

digest() { curl -fsI -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
  -H 'Accept: application/vnd.docker.distribution.manifest.v2+json' "http://$reg/v2/o/thing/manifests/$1" |
  tr -d '\r' | sed -n 's/^[Dd]ocker-[Cc]ontent-[Dd]igest: //p'; }
has() { grep -qw "$1" <<<"$(tags)"; }
tags() { curl -fs "http://$reg/v2/o/thing/tags/list" | jq -r '.tags // [] | sort | join(" ")'; }
build_of() { git -C "$tmp/repo.git" rev-list --count --first-parent "$1"; }

# a repo on crate that declares one image, from thing/, and a client in it
mkdir -p "$tmp/gh" && git init -q --bare -b main "$tmp/gh/repo.git"
"$root/bin/crate" init "$tmp/repo.git" "$tmp/gh/repo.git" >/dev/null
git init -q -b main "$tmp/client" && cd "$tmp/client" || exit 1
mkdir -p scripts thing
cat >crate.toml <<TOML
crate = "5"
image = "$alpine"
name = "repo"

[[images]]
publish = "$reg/o/thing"
containerfile = "thing/Containerfile"
inputs = ["thing"]
point = "latest"
test = "test \"\$(cat /note)\" = \"\$(cat thing/note)\""
TOML
printf 'FROM %s\nCOPY thing/note /note\nRUN echo thing > /etc/hostname\n' "$alpine" >thing/Containerfile
echo one >thing/note
printf '#!/bin/sh\ntrue\n' >scripts/check.sh && chmod +x scripts/check.sh
echo a >other
git add -A && git commit -qm "chore: start" && seed

# a change to the inputs: the check builds the image, and the green main publishes it under its build number
echo two >thing/note && git add -A && git commit -qm "feat: two" && out=$(land)
settle
first=$(build_of "$(main_of "$tmp/repo.git")")
if grep -q "crate: landed" <<<"$out" && grep -q "building $reg/o/thing" <<<"$out" && has "$first" && [ "$(digest latest)" = "$(digest "$first")" ]; then
  ok "a change to an image's inputs builds it in the check, and the green main publishes it as its build number and latest"
else not_ok "a change to an image's inputs builds it in the check, and the green main publishes it as its build number and latest" \
  "tags: $(tags); want $first, and latest at it; $(cat "$tmp/repo.git/crate/images/run.log" 2>&1)"; fi

# the image says which commit it is and which version, as an app's does: the full main sha as an OCI annotation on its
# manifest (OCI format, not docker), and its tag as the label org.opencontainers.image.version in its config
manifest=$(curl -fs -H 'Accept: application/vnd.oci.image.manifest.v1+json' -H 'Accept: application/vnd.docker.distribution.manifest.v2+json' "http://$reg/v2/o/thing/manifests/$first")
config=$(curl -fsL "http://$reg/v2/o/thing/blobs/$(jq -r '.config.digest' <<<"$manifest")")
if [ "$(jq -r '.mediaType' <<<"$manifest")" = "application/vnd.oci.image.manifest.v1+json" ] &&
  [ "$(jq -r '.annotations["org.opencontainers.image.revision"]' <<<"$manifest")" = "$(main_of "$tmp/repo.git")" ] &&
  [ "$(jq -r '.annotations["org.opencontainers.image.created"]' <<<"$manifest")" != null ] &&
  [ "$(jq -r '.config.Labels["org.opencontainers.image.version"]' <<<"$config")" = "$first" ]; then
  ok "the published image carries the main's full sha as its revision annotation (OCI), and its tag as its version label"
else not_ok "the published image carries the main's full sha as its revision annotation (OCI), and its tag as its version label" "$manifest
$config"; fi
# the point tag is the same image
if [ "$(digest latest)" = "$(digest "$first")" ]; then ok "the point tag holds the stamped image too"
else not_ok "the point tag holds the stamped image too"; fi

# the image is the commit's: its files have git's modes, not the umask's, and a RUN step's /etc/hostname is kept
"$engine" pull -q --tls-verify=false "$reg/o/thing:$first" >/dev/null
facts=$("$engine" run --rm --no-hostname "$reg/o/thing:$first" sh -c 'stat -c %a /note; cat /note /etc/hostname')
if [ "$facts" = $'644\ntwo\nthing' ]; then ok "the image is the commit's: modes 0644 under a umask of 0002, and its own /etc/hostname"
else not_ok "the image is the commit's: modes 0644 under a umask of 0002, and its own /etc/hostname" "$facts"; fi
"$engine" image rm -f "$reg/o/thing:$first" >/dev/null 2>&1

# its published line names the image and its tag, as an artifact's does, so a deploy is joined to its publish by version
if jq -e --arg v "$first" 'select(.layer == "image" and .step == "total" and .verdict == "pass" and .app == "thing" and .version == $v)' \
  "$tmp/repo.git/crate/log.jsonl" >/dev/null; then ok "the image's published line names its app and version"
else not_ok "the image's published line names its app and version" "$(grep '"layer":"image"' "$tmp/repo.git/crate/log.jsonl" | tail -2)"; fi

# a change elsewhere: no build, and nothing new published
before=$(tags)
echo b >other && git add -A && git commit -qm "fix: other" && out=$(land)
settle
if grep -q "crate: landed" <<<"$out" && ! grep -q "building $reg/o/thing" <<<"$out" && [ "$(tags)" = "$before" ]; then
  ok "a change outside the inputs builds nothing and publishes nothing"
else not_ok "a change outside the inputs builds nothing and publishes nothing" "tags: $(tags); $out"; fi

# a second change to the inputs: a new build number, latest follows it
echo three >thing/note && git add -A && git commit -qm "feat: three" && out=$(land)
settle
second=$(build_of "$(main_of "$tmp/repo.git")")
if [ "$second" -gt "$first" ] && has "$second" && [ "$(digest latest)" = "$(digest "$second")" ]; then
  ok "a later change to the inputs publishes a larger build number, and latest moves to it"
else not_ok "a later change to the inputs publishes a larger build number, and latest moves to it" "tags: $(tags); first $first, second $second"; fi

# a test that fails in the build refuses the change: here the image holds one note, the tree another
printf 'RUN echo other > /note\n' >>thing/Containerfile && git add -A && git commit -qm "feat: other note" && out=$(land)
if grep -q "crate: not landed" <<<"$out" && grep -q "the image $reg/o/thing failed its test" <<<"$out"; then
  ok "an image that fails its test, run inside it on the commit's tree, refuses the change"
else not_ok "an image that fails its test, run inside it on the commit's tree, refuses the change" "$out"; fi
git reset -q --hard HEAD~1

# a recipe that fails refuses the change, which does not land
printf 'RUN false\n' >>thing/Containerfile && git add -A && git commit -qm "feat: broken" && out=$(land)
if grep -q "crate: not landed" <<<"$out" && grep -q "the image $reg/o/thing did not build" <<<"$out"; then
  ok "an image that does not build refuses the change"
else not_ok "an image that does not build refuses the change" "$out"; fi

# A change that is refused leaves nothing in an image, though the run of it and the change behind it passed, and the image holds
# a file that its inputs do not name
git fetch -q "$tmp/repo.git" main && git checkout -q -B main FETCH_HEAD
sed -i 's|^COPY .*|COPY thing/note shared /|' thing/Containerfile
echo good >shared
printf '#!/bin/sh\n[ ! -e refused ] || [ -e behind ] || { sleep 7; exit 1; }\n' >scripts/check.sh
git add -A && git commit -qm "feat: a file that is not declared" && land >/dev/null
settle
export CRATE_MACHINE=$tmp/machine.toml
printf '[count]\ncheck = 2\npostsubmit = 1\nattempt = 1\n' >"$CRATE_MACHINE"
git checkout -qb refused && echo bad >shared && touch refused && git add -A && git commit -qm "feat: refused"
queue >/dev/null
git checkout -qb behind main && echo four >thing/note && touch behind && git add -A && git commit -qm "feat: behind"
queue >/dev/null
hash=
for _ in $(seq 60); do
  hash=$("$engine" images --format '{{.Repository}}:{{.Tag}}' | grep -- '-image-thing:' | while read -r ref; do
    [ "$("$engine" run --rm --network none "$ref" cat /note /shared 2>/dev/null | tr '\n' ' ')" != "four bad " ] || echo "$ref"
  done)
  [ -z "$hash" ] || break
  sleep 0.1
done
settle
third=$(build_of "$(main_of "$tmp/repo.git")")
"$engine" pull -q --tls-verify=false "$reg/o/thing:$third" >/dev/null
got=$("$engine" run --rm --network none "$reg/o/thing:$third" cat /note /shared 2>&1 | tr '\n' ' ')
if [ -n "$hash" ] && [ "$got" = "four good " ] && [ "$(git -C "$tmp/repo.git" log -1 --format=%s main)" = "feat: behind" ]; then
  ok "what is published holds nothing of a refused change that passed beside it"
else not_ok "what is published holds nothing of a refused change that passed beside it" "with both: $hash published: $got tags: $(tags)
$(tail -5 "$tmp/repo.git/crate/images/run.log")"; fi

echo "1..$n"
exit "$failed"
