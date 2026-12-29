#!/usr/bin/env bash
# The tests of an app's ship, on real git, the real engine and a real registry (a local one, over plain HTTP): a bare
# repo with crate on it whose [[apps]] publish, a second standing in for GitHub, and a client that lands changes. Each
# green main publishes each app whose inputs changed, the image its check ran, and its run files beside it; this suite
# reads them back from the registry as a node does.
set -uo pipefail
root=${CRATE_ROOT:-$(dirname "$(dirname "$(readlink -f "$0")")")} # the install to test: the built layout
alpine=docker.io/library/alpine@sha256:0f49f331d9212aff11b932863be4eb01cdf962969aa86dab7d1ee21ac6f5f52b
busybox=docker.io/library/busybox:latest
tmp=$(mktemp -d)
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
export XDG_CONFIG_HOME=$tmp/config # the push login is the suite's own
kept=localhost/crate-repo-app-
# shellcheck source=test/lib.sh
. "$(dirname "$(readlink -f "$0")")/lib.sh"
kept_refs() { "$engine" images --filter "reference=$kept*" --format '{{.Repository}}:{{.Tag}}'; }
trap sweep EXIT

serve_registry

login() { mkdir -p "$XDG_CONFIG_HOME/crate" && echo '{"auths":{}}' >"$XDG_CONFIG_HOME/crate/push-auth.json"; }
no_login() { rm -f "$XDG_CONFIG_HOME/crate/push-auth.json"; }

# app_folder <name> <port>: the folder <name> of an app: app.yaml, one Pod that serves the folder's note on <port>, its
# port named as the app, from the image the app ships; dev.yaml and prod.yaml, each a ConfigMap; and its Containerfile.
app_folder() {
  mkdir -p "$1"
  cat >"$1/app.yaml" <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $1
spec:
  containers:
    - name: web
      image: $reg/o/$1:VERSION
      ports:
        - { name: $1, containerPort: $2 }
      livenessProbe:
        exec: { command: ["wget", "-qO-", "http://127.0.0.1:$2/"] }
YAML
  printf 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\ndata:\n  WHERE: dev\n' "$1" >"$1/dev.yaml"
  printf 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\ndata:\n  WHERE: prod\n' "$1" >"$1/prod.yaml"
  cat >"$1/Containerfile" <<DOCKER
FROM $busybox
COPY $1/note /note
CMD ["sh", "-c", "mkdir -p /tmp/www && cp /note /tmp/www/index.html && exec httpd -f -p $2 -h /tmp/www"]
DOCKER
  echo first >"$1/note"
}

# setup [<more crate.toml>]: a fresh repo on crate with one app, shipped, that ships, and a client in it. Its first main
# is seeded, so it has no check, and no image.
setup() {
  cd "$tmp" && find "$tmp" -mindepth 1 -maxdepth 1 ! -name config -exec rm -rf {} +
  kept_refs | xargs -r "$engine" image rm >/dev/null 2>&1
  mkdir -p "$tmp/gh"
  git init -q --bare -b main "$tmp/gh/repo.git"
  "$root/bin/crate" init "$tmp/repo.git" "$tmp/gh/repo.git" >/dev/null
  git init -q -b main "$tmp/client"
  cd "$tmp/client" || exit 1
  mkdir -p scripts
  cat >crate.toml <<TOML
crate = "5"
image = "$alpine"
${1:-}

[[apps]]
name = "shipped"
folder = "shipped"
publish = "$reg/o/shipped"
inputs = ["."]
TOML
  app_folder shipped 8080
  cat >scripts/check.sh <<'SH'
#!/bin/sh
echo "app says $(wget -qO- http://shipped:8080/)"
echo "other says $(wget -qO- http://other:9090/ 2>/dev/null)"
echo "login seen: $(find / -name push-auth.json 2>/dev/null | head -1)"
SH
  chmod +x scripts/check.sh
  git add -A && git commit -qm "chore: start"
  seed
}

# change [<app>]: commit a new note of the app, shipped's when none is named, and land it.
change() { echo "$RANDOM$RANDOM" >"${1:-shipped}/note" && git add -A && git commit -qm "fix: $RANDOM" && land; }

tag_of() { git -C "$tmp/repo.git" rev-list --count --first-parent "$1"; }
published() { sort "$tmp/repo.git/crate/ship/published" 2>/dev/null | tr '\n' ' '; }
# kept_revs: the commit each kept image was built from, as its revision annotation says
kept_revs() {
  kept_refs | while read -r ref; do
    "$engine" image inspect --format '{{index .Annotations "org.opencontainers.image.revision"}}' "$ref"
  done | sort | tr '\n' ' '
}
# builds: how many builds of an app the checks of the queue did so far
builds() { jq -rs '[.[] | select(.layer == "check" and .step == "build")] | length' "$tmp/repo.git/crate/log.jsonl"; }
in_registry() { curl -fs -o /dev/null -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
  -H 'Accept: application/vnd.docker.distribution.manifest.v2+json' "http://$reg/v2/$1/manifests/$2"; }

# The node's side, as monkeydo's fetchArtifact reads it: the manifest by the pinned digest, proved against it; each
# layer by its digest, saved by its title; a .tar.gz title unpacked.
fetch() { # fetch <repository path> <digest> <into>
  local manifest digest title
  manifest=$(curl -fs -H 'Accept: application/vnd.oci.image.manifest.v1+json' "http://$reg/v2/$1/manifests/$2") || return 1
  [ "sha256:$(printf '%s' "$manifest" | sha256sum | cut -d' ' -f1)" = "$2" ] || { echo "the manifest is not its digest"; return 1; }
  digest=$(jq -r '.layers[0].digest' <<<"$manifest")
  title=$(jq -r '.layers[0].annotations["org.opencontainers.image.title"]' <<<"$manifest")
  [ "$title" = quadlets.tar.gz ] || { echo "the layer's title is $title"; return 1; }
  mkdir -p "$3" && curl -fsL "http://$reg/v2/$1/blobs/$digest" -o "$3/$title" || return 1
  [ "sha256:$(sha256sum "$3/$title" | cut -d' ' -f1)" = "$digest" ] || { echo "the layer is not its digest"; return 1; }
  tar -C "$3" -xzf "$3/$title"
}

# a green main publishes its app's image and its run files, and the pin line names them
login
setup
out=$(change)
settle
main=$(main_of "$tmp/repo.git")
tag=$(tag_of "$main")
pin=$(grep '^shipped ' "$tmp/repo.git/crate/ship/run.log" | tail -1)
digest=${pin##* }
if grep -q "crate: landed" <<<"$out" && grep -q "apps publish in the background" <<<"$out"; then
  ok "the land says its apps publish in the background, and does not wait for them"
else not_ok "the land says its apps publish in the background, and does not wait for them" "$out"; fi
if in_registry o/shipped "$tag"; then ok "the image is in the registry as its build number"
else not_ok "the image is in the registry as its build number" "$(cat "$tmp/repo.git/crate/ship/run.log")"; fi
image=$(curl -fs -H 'Accept: application/vnd.oci.image.manifest.v1+json' "http://$reg/v2/o/shipped/manifests/$tag")
if [ "$(jq -r '.annotations["org.opencontainers.image.revision"]' <<<"$image")" = "$main" ] &&
  [ "$(jq -r '.annotations["org.opencontainers.image.created"]' <<<"$image")" = "$(git -C "$tmp/repo.git" log -1 --format=%cI --date=iso-strict "$main" | xargs -I{} date -u -d {} +%Y-%m-%dT%H:%M:%SZ)" ]; then
  ok "the image's manifest names the commit as its revision, and the commit's time as its created time"
else not_ok "the image's manifest names the commit as its revision, and the commit's time as its created time" "$image"; fi
if ! in_registry o/shipped latest; then ok "no latest tag"; else not_ok "no latest tag"; fi
if [ "$pin" = "shipped $tag $reg/o/shipped-quadlets $digest" ] && [[ "$digest" == sha256:* ]]; then ok "the pin line names the app and its run files by their digest"
else not_ok "the pin line names the app and its run files by their digest" "pin: $pin"; fi
if jq -e --arg tag "$tag" --arg ref "$reg/o/shipped-quadlets@$digest" 'select(.layer == "release" and .event == "published" and .step == "total" and .verdict == "pass" and .app == "shipped" and .version == $tag and .ref == $ref)' \
  "$tmp/repo.git/crate/log.jsonl" >/dev/null; then ok "the record holds the pin line's app, version and artifact with its digest"
else not_ok "the record holds the pin line's app, version and artifact with its digest" "$(grep release "$tmp/repo.git/crate/log.jsonl")"; fi
if got=$(fetch o/shipped-quadlets "$digest" "$tmp/node" 2>&1) &&
  [ "$(find "$tmp/node" -type f ! -name quadlets.tar.gz -printf '%f\n' | sort | tr '\n' ' ')" = "shipped.kube shipped.prod.yaml shipped.yaml " ] &&
  grep -qx "Yaml=shipped.yaml" "$tmp/node/shipped.kube" && grep -qx "ConfigMap=shipped.prod.yaml" "$tmp/node/shipped.kube" &&
  grep -q "image: $reg/o/shipped:$tag\$" "$tmp/node/shipped.yaml" && grep -q "WHERE: prod" "$tmp/node/shipped.prod.yaml"; then
  ok "a node fetches the run files by the pin: the app's YAML with each image stamped, production's values, and a .kube that plays them"
else not_ok "a node fetches the run files by the pin: the app's YAML with each image stamped, production's values, and a .kube that plays them" "$got
$(find "$tmp/node" -type f 2>&1)"; fi
"$engine" pull -q --tls-verify=false "$reg/o/shipped:$tag" >/dev/null 2>&1
note=$("$engine" run --rm "$reg/o/shipped:$tag" cat /note 2>&1)
if [ "$note" = "$(cat shipped/note)" ]; then ok "the published image is the commit's app"
else not_ok "the published image is the commit's app" "$note"; fi
"$engine" image rm "$reg/o/shipped:$tag" >/dev/null 2>&1
if [ "$(published)" = "$reg/o/shipped:$tag " ] && [ "$(kept_revs)" = "$main " ]; then ok "the publish is noted as its ref, and the image stays for the checks to come"
else not_ok "the publish is noted as its ref, and the image stays for the checks to come" "published: $(published) kept: $(kept_revs)"; fi
if [[ "$(cat "$tmp/.events/published" 2>/dev/null)" == "repo $main "* ]]; then ok "the event names the repo and its green main"
else not_ok "the event names the repo and its green main" "$(cat "$tmp/.events/published" 2>&1)"; fi
if grep -q "login seen:" <<<"$out" && ! grep "login seen:" <<<"$out" | grep -q push-auth; then ok "the check sees no push login"
else not_ok "the check sees no push login" "$(grep 'login seen' <<<"$out")"; fi

# the form before [[apps]]: published holds the last commit alone, which the next publish reads as the app's tag of
# that commit, so no tag is pushed again
echo "$main" >"$tmp/repo.git/crate/ship/published"
change >/dev/null
settle
next=$(tag_of "$(main_of "$tmp/repo.git")")
if [ "$(published)" = "$(printf '%s\n' "$reg/o/shipped:$tag" "$reg/o/shipped:$next" | sort | tr '\n' ' ')" ] &&
  [ "$(jq -s --arg tag "$tag" '[.[] | select(.layer == "release" and .step == "total" and .verdict == "pass" and .version == $tag)] | length' "$tmp/repo.git/crate/log.jsonl")" = 1 ]; then
  ok "a published file of one commit is read as the app's tag at it, and that tag is not pushed again"
else not_ok "a published file of one commit is read as the app's tag at it, and that tag is not pushed again" "published: $(published)"; fi

# a failed publish leaves main green and its image kept; a newer green main takes its place; crate apply tries again
no_login
change >/dev/null
first=$(main_of "$tmp/repo.git")
settle
out=$(change)
settle
second=$(main_of "$tmp/repo.git")
if grep -q "crate: landed" <<<"$out" && ! grep -q ":$(tag_of "$second")\$" "$tmp/repo.git/crate/ship/published" &&
  grep -q "no push login at $XDG_CONFIG_HOME/crate/push-auth.json" "$tmp/repo.git/crate/ship/run.log" &&
  jq -e 'select(.layer == "release" and .step == "push" and .verdict == "error")' "$tmp/repo.git/crate/log.jsonl" >/dev/null; then
  ok "with no push login, main still lands, and the failed publish is recorded"
else not_ok "with no push login, main still lands, and the failed publish is recorded" "$out
$(tail -5 "$tmp/repo.git/crate/ship/run.log")"; fi
if [ "$(kept_revs)" = "$second " ]; then ok "the newer green main's image is kept, and the one it superseded is gone"
else not_ok "the newer green main's image is kept, and the one it superseded is gone" "kept: $(kept_revs) want: $second"; fi
login
printf 'GIT_HOME=%s\nGITHUB_BASE=%s\nREPOS=repo\n' "$tmp" "$tmp/gh" | "$root/bin/crate" apply - >/dev/null 2>&1
settle
if grep -qx "$reg/o/shipped:$(tag_of "$second")" "$tmp/repo.git/crate/ship/published" && in_registry o/shipped "$(tag_of "$second")" &&
  ! in_registry o/shipped "$(tag_of "$first")" && [ "$(kept_revs)" = "$second " ]; then
  ok "crate apply publishes the green main, not the one it superseded"
else not_ok "crate apply publishes the green main, not the one it superseded" "published: $(published) kept: $(kept_revs)
$(tail -5 "$tmp/repo.git/crate/ship/run.log")"; fi

# with postsubmit, the checked image waits until main is green, then publishes
setup 'postsubmit = "slow"'
out=$(change)
settle
main=$(main_of "$tmp/repo.git")
if [ "$(cat "$tmp/repo.git/crate/postsubmit/green" 2>/dev/null)" = "$main" ] && [ "$(published)" = "$reg/o/shipped:$(tag_of "$main") " ] &&
  in_registry o/shipped "$(tag_of "$main")"; then
  ok "with postsubmit, the image publishes once main is green"
else not_ok "with postsubmit, the image publishes once main is green" "main: $main green: $(cat "$tmp/repo.git/crate/postsubmit/green" 2>/dev/null) published: $(published) kept: $(kept_revs)
running: $(pgrep -fa "crate" | grep "$tmp" | head -5)
postsubmit: $(tail -5 "$tmp/repo.git/crate/postsubmit/run.log" 2>/dev/null; tail -5 "$tmp/repo.git/crate/postsubmit/${main:0:12}.log" 2>/dev/null)
ship: $(tail -5 "$tmp/repo.git/crate/ship/run.log" 2>/dev/null)
worker: $(tail -5 "$tmp/repo.git/crate/worker.log" 2>/dev/null)"; fi

# two apps of one repo, each its own Pod, built and shipped on its own: a change to one app's inputs checks and
# publishes that app alone, by the build number of its own last change, and an app's own .kube ships as it is
login
setup
sed -i '/^inputs = \["."\]$/d' crate.toml
cat >>crate.toml <<TOML

[[apps]]
name = "other"
folder = "other"
publish = "$reg/o/other"
TOML
app_folder other 9090
printf '[Kube]\nYaml=other.yaml\nConfigMap=other.prod.yaml\nUserNS=auto\n' >other/other.kube
git add -A && git commit -qm "feat: a second app"
out=$(land)
settle
both=$(tag_of "$(main_of "$tmp/repo.git")")
if grep -q "app says first" <<<"$out" && grep -q "other says first" <<<"$out" &&
  [ "$(published)" = "$(printf '%s\n' "$reg/o/other:$both" "$reg/o/shipped:$both" | sort | tr '\n' ' ')" ]; then
  ok "a change to crate.toml, an input of each app, checks and publishes both"
else not_ok "a change to crate.toml, an input of each app, checks and publishes both" "$out
published: $(published)
$(tail -5 "$tmp/repo.git/crate/ship/run.log")"; fi
before=$(builds)
out=$(change other)
settle
main=$(main_of "$tmp/repo.git")
tag=$(tag_of "$main")
built=$(jq -rs '[.[] | select(.layer == "check" and .step == "build") | .app] | .[-1:] | join(" ")' "$tmp/repo.git/crate/log.jsonl")
builds=$(builds)
if grep -Eq "other says $(cat other/note) *\$" <<<"$out" && grep -Eq "app says $(cat shipped/note) *\$" <<<"$out" &&
  [ "$built" = other ] && [ "$builds" = "$((before + 1))" ]; then
  ok "the check plays both apps, and builds only the one the change touched"
else not_ok "the check plays both apps, and builds only the one the change touched" "built: $built, builds: $before then $builds
$out"; fi
# the registry is the suite's, so the published file says what this repo pushed
if in_registry o/other "$tag" &&
  [ "$(published)" = "$(printf '%s\n' "$reg/o/other:$both" "$reg/o/other:$tag" "$reg/o/shipped:$both" | sort | tr '\n' ' ')" ] &&
  [[ "$(cat "$tmp/.events/published" 2>/dev/null)" == "repo $main "* ]]; then
  ok "only the app the change touched publishes, as its own build number"
else not_ok "only the app the change touched publishes, as its own build number" "published: $(published)
event: $(cat "$tmp/.events/published" 2>&1) want: repo $main
$(tail -5 "$tmp/repo.git/crate/ship/run.log")"; fi
pin=$(grep '^other ' "$tmp/repo.git/crate/ship/run.log" | tail -1)
rm -rf "$tmp/node"
if got=$(fetch o/other-quadlets "${pin##* }" "$tmp/node" 2>&1) && grep -qx "UserNS=auto" "$tmp/node/other.kube" &&
  grep -q "image: $reg/o/other:$tag\$" "$tmp/node/other.yaml"; then
  ok "a node fetches the app's own .kube as it is, beside its YAML stamped with its tag"
else not_ok "a node fetches the app's own .kube as it is, beside its YAML stamped with its tag" "pin: $pin
$got"; fi

# podman gives a build that it has already made of the same files, with the commit that one was made of, which may be of a run
# that was refused. The image that is kept is one of its own, and names the commit that landed. The one before it goes, by its
# own name: the name that a person gave the same image stays
old=$(kept_refs | grep -- '-app-shipped:')
"$engine" tag "$old" localhost/persons:own
echo aside >shipped/aside && git add -A && git commit -qm "fix: an input that is not in the image"
out=$(land)
settle
main=$(main_of "$tmp/repo.git")
if grep -q "$main" <<<"$(kept_revs)" && in_registry o/shipped "$(tag_of "$main")"; then
  ok "an app whose build podman had already is kept and published under the commit that landed"
else not_ok "an app whose build podman had already is kept and published under the commit that landed" "main: $main kept: $(kept_revs) published: $(published)
$out"; fi
if "$engine" image exists localhost/persons:own && ! kept_refs | grep -qx "$old"; then ok "a kept image goes by its own name alone"
else not_ok "a kept image goes by its own name alone" "$("$engine" images)"; fi

# an image that names a commit which is not on main (its run was refused) is neither run nor published. An app that no change
# touches is built when it has no other, for the checks to come and for no publish
stray=$(kept_refs | grep -- '-app-shipped:')
"$engine" image rm "$stray" >/dev/null
printf 'FROM scratch\n' | "$engine" build --annotation org.opencontainers.image.revision="$(git commit-tree -m stray "HEAD^{tree}")" -t "$stray" - >/dev/null
sed -i "\\|/shipped:|d" "$tmp/repo.git/crate/ship/published"
was=$(published)
echo word >word && git add -A && git commit -qm "docs: a word"
out=$(land)
settle
"$root/bin/crate" ship "$tmp/repo.git" >/dev/null 2>&1
if grep -Eq "app says $(cat shipped/note) *\$" <<<"$out" && [ "$(published)" = "$was" ] &&
  [ "$("$engine" image inspect --format '{{len .RootFS.Layers}}' "$stray" 2>/dev/null || echo 0)" = 0 ]; then
  ok "an image of a run that never landed is neither run nor published"
else not_ok "an image of a run that never landed is neither run nor published" "published: $(published) was: $was kept: $(kept_revs)
$out"; fi
before=$(builds)
echo again >word && git commit -qam "docs: again"
out=$(land)
settle
if grep -Eq "app says $(cat shipped/note) *\$" <<<"$out" && [ "$(published)" = "$was" ] && [ "$(builds)" = "$before" ]; then
  ok "an untouched app with no image is built by one check, and by none after it"
else not_ok "an untouched app with no image is built by one check, and by none after it" "builds: $before then $(builds) published: $(published) kept: $(kept_refs) $(kept_revs)
$out"; fi

# a release of three apps says published once, after the last one: an update bot never reads a part of it. The events file
# is a FIFO here, so each event is a line of its own and none overwrites the one before
setup
sed -i '/^inputs = \["."\]$/d' crate.toml
for app in second third; do
  printf '\n[[apps]]\nname = "%s"\nfolder = "%s"\npublish = "%s/o/%s"\n' "$app" "$app" "$reg" "$app" >>crate.toml
done
app_folder second 9091
app_folder third 9092
mkdir -p "$tmp/.events" && mkfifo "$tmp/.events/published"
exec 8<>"$tmp/.events/published"
said() { while IFS= read -r -t 1 -u 8 line; do echo "$line"; done; }
git add -A && git commit -qm "feat: three apps"
out=$(land)
settle
events=$(said)
main=$(main_of "$tmp/repo.git")
if [ "$(published | wc -w)" = 3 ] && [ "$(wc -l <<<"$events")" = 1 ] && [[ "$events" == "repo $main "* ]]; then
  ok "a release of three apps is one event"
else not_ok "a release of three apps is one event" "published: $(published)
events: $events
$out"; fi

# the second app's publish fails, by a web server that is no registry: the first one is out, and nothing says so until
# a start publishes the rest
"$engine" run -d --name no-registry -p 127.0.0.1::80 "$busybox" httpd -f -p 80 >/dev/null
none=localhost:$("$engine" port no-registry 80/tcp | sed 's/.*://')
sed -i "s|^publish = \"$reg/o/second\"|publish = \"$none/o/second\"|" crate.toml
git add -A && git commit -qm "fix: a registry that is none"
out=$(land)
settle
events=$(said)
tag=$(tag_of "$(main_of "$tmp/repo.git")")
if grep -q "o/shipped:$tag" <<<"$(published)" && ! grep -q "o/third:$tag" <<<"$(published)" && [ -z "$events" ]; then
  ok "a release whose second app fails is no event"
else not_ok "a release whose second app fails is no event" "published: $(published)
events: $events
$(tail -5 "$tmp/repo.git/crate/ship/run.log")"; fi
echo "$none/o/second:$tag" >>"$tmp/repo.git/crate/ship/published" # that registry has it now
"$root/bin/crate" ship "$tmp/repo.git" >/dev/null 2>&1
settle
events=$(said)
if grep -q "o/third:$tag" <<<"$(published)" && [ "$(wc -l <<<"$events")" = 1 ] && [ -n "$events" ]; then
  ok "the start that publishes the rest of it is the one event"
else not_ok "the start that publishes the rest of it is the one event" "published: $(published)
events: $events"; fi
exec 8>&-

# A change that is refused leaves nothing in an image, though the run of it and the change behind it passed, and the app copies
# a file that it does not declare, so no change touches it
setup
export CRATE_MACHINE=$tmp/machine.toml
printf '[count]\ncheck = 2\npostsubmit = 1\nattempt = 1\n' >"$CRATE_MACHINE"
sed -i '/^inputs = /d' crate.toml
sed -i 's|^COPY .*|COPY shipped/note shared /|' shipped/Containerfile
echo good >shared
printf '#!/bin/sh\n[ ! -e refused ] || [ -e behind ] || { sleep 6; exit 1; }\n' >scripts/check.sh
git add -A && git commit -qm "chore: a file that is not declared"
seed
git checkout -qb refused && echo bad >shared && touch refused && git add -A && git commit -qm "fix: refused"
queue >/dev/null
git checkout -qb behind main && touch behind && git add -A && git commit -qm "fix: behind"
queue >/dev/null
for _ in $(seq 60); do
  both=$(kept_refs | head -1)
  [ -z "$both" ] || break
  sleep 0.1
done
shared() { "$engine" run --rm --network none "$1" cat /shared 2>&1; }
both="$both $(shared "$both") $(kept_revs)"
settle
main=$(main_of "$tmp/repo.git")
kept_now=$(kept_refs)
if grep -q " bad " <<<"$both" && [ "$(git -C "$tmp/repo.git" log -1 --format=%s main)" = "fix: behind" ] && ! git -C "$tmp/repo.git" cat-file -e main:refused 2>/dev/null &&
  [ "$(wc -w <<<"$kept_now")" = 1 ] && [ "$(shared "$kept_now")" = good ] && [ "$(kept_revs)" = "$main " ] && [ -z "$(published)" ]; then
  ok "a run with a refused change leaves no image, and the run that lands after it keeps a right one"
else not_ok "a run with a refused change leaves no image, and the run that lands after it keeps a right one" "with both: $both
main: $main $(git -C "$tmp/repo.git" log --format=%s main | tr '\n' ,) kept: $kept_now $(shared "$kept_now") $(kept_revs) published: $(published)
$(cat "$tmp"/repo.git/crate/log.jsonl | jq -c 'select(.step=="total" or .step=="build")' | cut -c1-200)"; fi
unset CRATE_MACHINE

# an app with no publish never ships. Its image stays for the next check, and crate apply takes the older one away
setup
sed -i '/^publish = /d' crate.toml
git commit -qam "chore: no ship"
change >/dev/null
change >/dev/null
settle
two=$(kept_revs | wc -w)
printf 'GIT_HOME=%s\nGITHUB_BASE=%s\nREPOS=repo\n' "$tmp" "$tmp/gh" | "$root/bin/crate" apply - >/dev/null 2>&1
if [ "$two" -ge 2 ] && [ "$(kept_revs)" = "$(main_of "$tmp/repo.git") " ] && [ ! -s "$tmp/repo.git/crate/ship/published" ]; then
  ok "an app with no publish ships nothing, and crate apply leaves the image of its main alone"
else not_ok "an app with no publish ships nothing, and crate apply leaves the image of its main alone" "$two kept, then: $(kept_revs)"; fi

echo "1..$n"
exit "$failed"
