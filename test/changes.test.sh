#!/usr/bin/env bash
# The tests of what a change runs, on real git, the real engine and a real registry: a repo with an app that ships and holds
# a Markdown file, whose crate.toml says in [[changes]] what each kind of change needs. A change that touches notes alone
# lands with no build, no app and no check, and the record says so. Every other change runs what it can break.
set -uo pipefail
root=${CRATE_ROOT:-$(dirname "$(dirname "$(readlink -f "$0")")")} # the install to test: the built layout
alpine=docker.io/library/alpine@sha256:0f49f331d9212aff11b932863be4eb01cdf962969aa86dab7d1ee21ac6f5f52b
tmp=$(mktemp -d)
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
export XDG_CONFIG_HOME=$tmp/config # the push login is the suite's own
# shellcheck source=test/lib.sh
. "$(dirname "$(readlink -f "$0")")/lib.sh"
trap sweep EXIT
serve_registry
mkdir -p "$XDG_CONFIG_HOME/crate" && echo "{\"auths\":{}}" >"$XDG_CONFIG_HOME/crate/push-auth.json"
log=$tmp/repo.git/crate/log.jsonl

# setup [<more crate.toml>]: a fresh repo on crate and a client in it. The notes are named, web/page.md by
# mistake. guide.md, which the check reads, is not, so it is code. A pin needs the check called pins. The app web serves web/page.md.
setup() {
  cd "$tmp" && find "$tmp" -mindepth 1 -maxdepth 1 ! -name config -exec rm -rf {} +
  git init -q --bare -b main "$tmp/github.git"
  "$root/bin/crate" init "$tmp/repo.git" "$tmp/github.git" >/dev/null
  git init -q -b main "$tmp/client"
  cd "$tmp/client" || exit 1
  mkdir -p scripts web notes pins
  cat >crate.toml <<TOML
crate = "5"
image = "$alpine"
${1:-}

[[apps]]
name = "web"
folder = "web"
publish = "$reg/o/web"

[[changes]]
name = "notes"
files = ["README.md", "notes/**", "web/page.md"]
checks = []

[[changes]]
name = "pins"
files = ["pins/*"]
checks = ["pins"]
TOML
  cat >web/app.yaml <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: web
spec:
  containers:
    - name: web
      image: $reg/o/web:VERSION
      ports:
        - { name: web, containerPort: 8080 }
      livenessProbe:
        exec: { command: ["wget", "-qO-", "http://127.0.0.1:8080/"] }
YAML
  printf "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: web\ndata:\n  WHERE: dev\n" | tee web/dev.yaml >web/prod.yaml
  cat >web/Containerfile <<DOCKER
FROM docker.io/library/busybox:latest
COPY web/page.md /page.md
CMD ["sh", "-c", "mkdir -p /tmp/www && cp /page.md /tmp/www/index.html && exec httpd -f -p 8080 -h /tmp/www"]
DOCKER
  cat >scripts/check.sh <<SH
#!/bin/sh
echo "check ran: \${*:-everything}"
[ ! -f slow ] || until [ -e "$tmp/repo.git/go" ]; do sleep 0.1; done # a slow one ends when the suite says so
! grep -q broken guide.md || { echo "check failed at: guide.md"; exit 1; }
SH
  chmod +x scripts/check.sh
  echo first | tee README.md notes/a.md guide.md web/page.md pins/app code >/dev/null
  git add -A && git commit -qm "chore: start"
  seed
}

commit() { git add -A && git commit -qm "$1"; }
checks() { cat "$log" 2>/dev/null | jq -s "[.[] | select(.layer == \"check\") | .run] | unique | length"; }
# land_of <sha>: the verdict of the change, and what the record says of what did not run
land_of() { jq -r --arg c "$1" "select(.layer == \"land\" and .commit == \$c and .step == \"total\") | \"\(.verdict): \(.reason // \"-\")\"" "$log"; }

# skips <what>: HEAD lands with no run of a check, and says so to its pusher and on the record
skips() {
  local sha before out
  sha=$(git rev-parse HEAD) before=$(checks)
  out=$(land)
  if grep -q "crate: landed" <<<"$out" && [ "$(checks)" = "$before" ] && ! grep -q "check ran" <<<"$out" &&
    grep -q "crate: no check runs: " <<<"$out" && [[ "$(land_of "$sha")" == "pass: no check ran: "* ]]; then ok "$1"
  else not_ok "$1" "checks: $before then $(checks); the land: $(land_of "$sha")
$out"; fi
}
# runs <args> <what>: HEAD lands by a check that ran with args
runs() {
  local sha out
  sha=$(git rev-parse HEAD)
  out=$(land)
  if grep -q "crate: landed" <<<"$out" && grep -q "check ran: $1 *\$" <<<"$out" && [ "$(land_of "$sha")" = "pass: -" ]; then ok "$2"
  else not_ok "$2" "the land: $(land_of "$sha")
$out"; fi
}

setup
echo second >web/page.md && commit "a page"
runs everything "Markdown that an app is built from runs everything"
settle
page() { "$engine" run --rm --tls-verify=false --pull=always "$reg/o/web:$(git rev-list --count --first-parent HEAD)" cat /page.md 2>/dev/null; }
if [ "$(page)" = second ]; then ok "and the image that holds it is published"
else not_ok "and the image that holds it is published" "$(cat "$tmp/repo.git/crate/ship/run.log" 2>&1)"; fi

echo second >README.md && echo second >notes/a.md && commit "notes"
start=$(date +%s%N)
skips "a change of notes alone lands with no build, no app and no check, and the record says what was skipped and why"
echo "# a change of notes alone: $((($(date +%s%N) - start) / 1000000)) ms"
settle
if [ "$(main_of "$tmp/github.git")" = "$(git rev-parse HEAD)" ] && [ "$(wc -l <"$tmp/repo.git/crate/ship/published")" = 1 ]; then
  ok "it goes to GitHub, and publishes no image"
else not_ok "it goes to GitHub, and publishes no image" "$(cat "$tmp/repo.git/crate/ship/published")"; fi

git rm -q notes/a.md && commit "one note less"
skips "a note that is deleted is a change of notes"

echo second >guide.md && commit "the guide"
runs everything "Markdown that the repo does not name as a note runs everything"
before=$(main_of "$tmp/repo.git")
echo broken >guide.md && commit "a broken guide"
out=$(land)
if [ "$(main_of "$tmp/repo.git")" = "$before" ] && grep -q "check failed at: guide.md" <<<"$out"; then ok "and it does not land when it breaks the check"
else not_ok "and it does not land when it breaks the check" "$out"; fi
git reset -q --hard "$before"

echo third >README.md && echo second >code && commit "a note and code"
runs everything "a change of a note and code runs everything"
mkdir -p notes && git mv code notes/code.md && commit "code becomes a note"
runs everything "a file that was code and is renamed to a note is a change of code"
ln -s ../guide.md notes/link.md && commit "a link"
runs everything "a link that is named as a note is not one"
sed -i "s#\"pins/\*\"#\"pins/*\", \"crate.toml\"#" crate.toml && commit "crate.toml calls itself a pin"
runs everything "a change of crate.toml runs everything, whatever crate.toml says of it"

echo second >pins/app && commit "a pin"
out_before=$(jq -s length "$log")
sha=$(git rev-parse HEAD)
out=$(land)
if grep -q "crate: landed" <<<"$out" && grep -q "check ran: pins *$" <<<"$out" &&
  tail -n "+$((out_before + 1))" "$log" | jq -se "any(.[]; .layer == \"check\" and .step == \"total\" and .verdict == \"pass\" and (.reason // \"\" | startswith(\"only the checks pins ran: \")))" >/dev/null; then
  ok "a kind of change runs the checks it names and no other, and the record says so"
else not_ok "a kind of change runs the checks it names and no other, and the record says so" "$out
$(tail -n 5 "$log")"; fi
echo third >pins/app && echo fourth >README.md && commit "a pin and a note"
out=$(land)
if grep -q "check ran: pins *$" <<<"$out"; then ok "two kinds in one change run what both need"
else not_ok "two kinds in one change run what both need" "$out"; fi

# "no check" is said of files that are named, never of all Markdown: what is forgotten must run more, not less
before=$(main_of "$tmp/repo.git")
sed -i "s#\"notes/\*\*\"#\"**/*.md\"#" crate.toml && commit "all Markdown is a note"
out=$(land)
if [ "$(main_of "$tmp/repo.git")" = "$before" ] && grep -q "crate: not landed" <<<"$out" && grep -q "name the folder or the file" <<<"$out"; then
  ok "a crate.toml that calls all Markdown a note is refused, and says what to write"
else not_ok "a crate.toml that calls all Markdown a note is refused, and says what to write" "$out"; fi
git reset -q --hard "$before"

# main moves under a note: what counts is what the note changes, not what main got meanwhile
old=$(git rev-parse HEAD)
echo third >code2 && commit "code first" && land >/dev/null
moved=$(main_of "$tmp/repo.git")
git checkout -q --detach "$old" && echo fifth >README.md && commit "a note on the old main"
skips "a note made on an older main lands on the new one with no check"
if [ "$(git -C "$tmp/repo.git" rev-parse main^)" = "$moved" ]; then ok "and it is on top of what main got meanwhile"
else not_ok "and it is on top of what main got meanwhile" "$(git -C "$tmp/repo.git" log --oneline -3 main)"; fi

# batch <first> <second>: two changes that wait behind a slow one, so that one run takes both; sets one and two, their shas,
# and counts the checks after the slow one
batch() {
  git checkout -q -B main "$(main_of "$tmp/repo.git")" 2>/dev/null
  git fetch -q "$tmp/repo.git" main && git reset -q --hard FETCH_HEAD
  rm -f "$tmp/repo.git/go" && mkdir -p notes
  touch slow && commit "slow" && queue >/dev/null
  for _ in $(seq 1 300); do grep -qs "check ran" "$CRATE_LOGS/repo/land-$(git rev-parse HEAD).log" && break; sleep 0.1; done
  echo "$RANDOM" >"$1" && commit "the first" && one=$(git rev-parse HEAD) && queue >/dev/null
  echo "$RANDOM" >"$2" && commit "the second" && two=$(git rev-parse HEAD) && queue >/dev/null
  batched=$(checks) # the slow one has steps on the record already
  touch "$tmp/repo.git/go"
  settle
  batched=$(($(checks) - batched))
  git fetch -q "$tmp/repo.git" main && git reset -q --hard FETCH_HEAD && git rm -q slow && commit "fast" && land >/dev/null
}
batch README.md notes/b.md
if [ "$batched" = 0 ] && [[ "$(land_of "$one")" == "pass: no check ran: "* ]] && [[ "$(land_of "$two")" == "pass: no check ran: "* ]]; then
  ok "a batch of notes alone lands with no check, and each change says so"
else not_ok "a batch of notes alone lands with no check, and each change says so" "checks: $batched; $(land_of "$one"); $(land_of "$two")"; fi
batch README.md code3
if [ "$batched" = 1 ] && [ "$(land_of "$one")" = "pass: -" ] && [ "$(land_of "$two")" = "pass: -" ]; then
  ok "a batch that holds a note and code is checked as code, once"
else not_ok "a batch that holds a note and code is checked as code, once" "checks: $batched; $(land_of "$one"); $(land_of "$two")"; fi

# a version is made of what passed: a note that asks for one is checked
setup "ship = \"source\""
git -C "$tmp/repo.git" tag v1.0.0 main
echo second >README.md && commit "docs: a note"
skips "a note that asks for no version lands with no check"
echo third >README.md && commit "fix: a note that makes a version"
runs everything "a note that makes a version runs everything"

# postsubmit: a green main that only gets notes is green with no slow set. Else its slow set runs, as before
setup "postsubmit = \"slow\""
echo second >code && commit "code" && land >/dev/null && settle
slow() { jq -s "[.[] | select(.layer == \"postsubmit\") | .run] | unique | length" "$log"; }
before=$(slow)
echo second >README.md && commit "a note"
sha=$(git rev-parse HEAD)
skips "with postsubmit, a note lands with no check"
settle
if [ "$before" = 1 ] && [ "$(slow)" = 1 ] && [ "$(main_of "$tmp/github.git")" = "$sha" ] && [[ "$(land_of "$sha")" == *"; postsubmit did not run either" ]]; then
  ok "and with no slow set: it is green at once, goes to GitHub, and the record says so"
else not_ok "and with no slow set: it is green at once, goes to GitHub, and the record says so" "postsubmits: $before then $(slow); $(land_of "$sha"); github $(main_of "$tmp/github.git"), change $sha"; fi

echo "1..$n"
exit "$failed"
