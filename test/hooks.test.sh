#!/usr/bin/env bash
# The tests of crate's merge queue through its hooks, on real git and the real engine: a throwaway bare repo with
# crate on it, a second standing in for GitHub, and a tiny repo whose check runs in alpine and passes or fails as its
# file `verdict` says.
set -uo pipefail
repo=$(dirname "$(dirname "$(readlink -f "$0")")")
root=${CRATE_ROOT:-$repo} # the install to test: the built layout
alpine=docker.io/library/alpine@sha256:0f49f331d9212aff11b932863be4eb01cdf962969aa86dab7d1ee21ac6f5f52b
tmp=$(mktemp -d)
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
# shellcheck source=test/lib.sh
. "$repo/test/lib.sh"
trap sweep EXIT
just_on "$alpine"

# A fresh bare repo with crate on it, seeded with the client's first commit, and the client.
setup() {
  pkill -f "crate queue $tmp" 2>/dev/null
  cd "$tmp" && rm -rf "${tmp:?}"/*
  git init -q --bare -b main "$tmp/github.git"
  "$root/bin/crate" init "$tmp/repo.git" "$tmp/github.git" >/dev/null
  git init -q -b main "$tmp/client"
  cd "$tmp/client" || exit 1
  printf 'crate = "5"\nimage = "%s"\n' "$just" >crate.toml
  four <<'SH'
echo "checking"
echo "schema=$(sha256sum "$CRATE_CHANGE_EVENT_SCHEMA" | cut -d' ' -f1) at $CRATE_CHANGE_EVENT_SCHEMA"
if (: >>"$CRATE_CHANGE_EVENT_SCHEMA") 2>/dev/null; then echo "schema=writable"; fi
[ ! -f slow ] || until [ -e go ]; do sleep 0.1; done # a slow one ends when the suite says so
[ "$(cat verdict)" = pass ] || { echo "check failed at: verdict"; exit 1; }
echo "check passed"
SH
  echo pass >verdict
  git add -A && git commit -qm one
  seed
}

# steps <kind>: the steps of the repo's last run of kind on the record, each step:result.
steps() {
  jq -r -s --arg k "$1" '[.[] | select(.layer == $k)] | (last.run) as $r | map(select(.run == $r) | "\(.step):\(.verdict)") | join(" ")' \
    "$tmp/repo.git/crate/log.jsonl" 2>/dev/null
}

# a green land: main moves to it, and it is copied to github
setup
echo a >a && git add a && git commit -qm a
out=$(land)
if [ "$(main_of "$tmp/repo.git")" = "$(git rev-parse HEAD)" ] &&
  grep -q "^remote: crate: landed" <<<"$out" && [ "$(git -C "$tmp/repo.git" rev-parse "refs/landed/$(git rev-parse HEAD)")" = "$(git rev-parse HEAD)" ]; then
  ok "a green land moves main, its verdict comes back to the push, and refs/landed keeps it"
else not_ok "a green land moves main, and its verdict comes back to the push" "$out"; fi
if [ "$(main_of "$tmp/github.git")" = "$(git rev-parse HEAD)" ]; then ok "main is copied to github"
else not_ok "main is copied to github"; fi

# the change_event contract: every check reads it, read-only, at the path CRATE_CHANGE_EVENT_SCHEMA names, and its bytes
# are the install's share copy, which are the ones the binary embeds
want=$(sha256sum "$root/share/change-event.schema.json" | cut -d' ' -f1)
if grep -q "schema=$want at /run/crate/change-event.schema.json" <<<"$out" && ! grep -q "schema=writable" <<<"$out"; then
  ok "a check reads the change_event contract, read-only, at the path its variable names, the install's own bytes"
else not_ok "a check reads the change_event contract, read-only, at the path its variable names, the install's own bytes" "want $want: $(grep schema <<<"$out")"; fi

# the record: the check is a run with each step timed, the change's land a run with its wait, and the copy a run
if [ "$(steps check)" = "image:pass hold:pass tools:pass format:pass lint:pass types:pass test:pass total:pass" ] &&
  [ "$(steps land)" = "wait:pass total:pass" ] && [ "$(steps mirror)" = "total:pass" ] &&
  grep -q "crate: image [0-9]*s, hold .*, format [0-9]*s, lint [0-9]*s, types [0-9]*s, test [0-9]*s; total [0-9]*s, pass" <<<"$out"; then
  ok "the check, the land and the copy are runs on the record, and the push shows the check's summary"
else not_ok "the check, the land and the copy are runs on the record, and the push shows the check's summary" "check: $(steps check)
land: $(steps land)
mirror: $(steps mirror)
$out"; fi

# a red land is not landed: its output and why come back, main has not moved, and it leaves the queue
before=$(main_of "$tmp/repo.git")
echo fail >verdict && git commit -qam red
out=$(land)
if [ "$(main_of "$tmp/repo.git")" = "$before" ] && grep -q "check failed at: verdict" <<<"$out" &&
  grep -q "^remote: crate: not landed: " <<<"$out" && [ -z "$(git -C "$tmp/repo.git" for-each-ref refs/queue/)" ]; then
  ok "a red land is not landed, with its output, and main has not moved"
else not_ok "a red land is not landed, with its output, and main has not moved" "$out"; fi
git reset -q --hard "$before"

# a push to main is refused: only the queue moves it
echo b >b && git add b && git commit -qm b
out=$(git push "$tmp/repo.git" HEAD:main 2>&1)
if [ "$(main_of "$tmp/repo.git")" = "$before" ] && grep -q "main moves only through the merge queue" <<<"$out"; then
  ok "a push to main is refused"
else not_ok "a push to main is refused" "$out"; fi

# a queue ref that is not its commit is refused, as is a change main holds already
out=$(git push "$tmp/repo.git" "HEAD:refs/queue/$before" 2>&1)
out2=$(git push "$tmp/repo.git" "$before:refs/queue/$before" 2>&1)
if grep -q "is not the commit it names" <<<"$out" && grep -q "is on main already" <<<"$out2"; then
  ok "a queue ref must be the commit it names, and not one main holds"
else not_ok "a queue ref must be the commit it names, and not one main holds" "$out
$out2"; fi

# only crate writes refs/landed: a pushed one is refused
out=$(git push "$tmp/repo.git" "HEAD:refs/landed/$(git rev-parse HEAD)" 2>&1)
if grep -q "only crate writes refs/landed" <<<"$out" &&
  ! git -C "$tmp/repo.git" rev-parse -q --verify "refs/landed/$(git rev-parse HEAD)" >/dev/null; then
  ok "a pushed refs/landed is refused"
else not_ok "a pushed refs/landed is refused" "$out"; fi

# a branch is free to push, and is not checked; deleting it is refused
out=$(git push "$tmp/repo.git" HEAD:refs/heads/wip 2>&1)
del=$(git push "$tmp/repo.git" :refs/heads/wip 2>&1)
if git -C "$tmp/repo.git" rev-parse -q --verify refs/heads/wip >/dev/null && ! grep -q "crate: run" <<<"$out" &&
  grep -q "is kept" <<<"$del"; then
  ok "a branch push runs no check, and is not deleted"
else not_ok "a branch push runs no check, and is not deleted" "$out
$del"; fi

# two lands at once from two clients on the same main: both land, checked side by side, and neither rebases
setup
git clone -q "$tmp/repo.git" "$tmp/second"
git -C "$tmp/second" config user.email t@t && git -C "$tmp/second" config user.name t
touch slow && git add slow && git commit -qm first
(cd "$tmp/second" && touch slow other && git add slow other && git commit -qm second)
land >"$tmp/a.out" &
a=$!
began() { # wait until the check of that folder's change runs, or that land is over
  until grep -q "^checking" "$CRATE_LOGS/repo/land-$(git -C "$1" rev-parse HEAD).log" 2>/dev/null || ! kill -0 "$2" 2>/dev/null; do sleep 0.05; done
}
began "$tmp/client" $a
(cd "$tmp/second" && land) >"$tmp/b.out" &
b=$!
began "$tmp/second" $b
sleep 1 # the record's times are whole seconds
touch "$tmp/repo.git/crate/runs/0/go" "$tmp/repo.git/crate/runs/1/go"
wait $a
wait $b
landed=$(git -C "$tmp/repo.git" log --format=%s main | head -2 | tr '\n' ' ')
overlap=$(jq -r -s '[.[] | select(.layer == "check" and .step == "total")] | .[-2:] |
  if ((.[1].ts | fromdateiso8601) - .[1].duration_s < (.[0].ts | fromdateiso8601)) then "yes" else "no" end' \
  "$tmp/repo.git/crate/log.jsonl")
if [ "$landed" = "second first " ] && grep -q "crate: landed" "$tmp/a.out" && grep -q "crate: landed" "$tmp/b.out" &&
  [ "$overlap" = yes ]; then
  ok "two lands at once both land, checked side by side, with no rebase"
else not_ok "two lands at once both land, checked side by side, with no rebase" "main: $landed overlap: $overlap
$(cat "$tmp/a.out" "$tmp/b.out")"; fi

# the worker is killed just after main moved, at the copy to a GitHub that hangs: who waits for the land still gets its answer,
# with no second check, and the copy and the version go out
setup
sed -i '1a ship = "source"' crate.toml && git commit -qam ships && git push -q "$tmp/repo.git" HEAD:refs/heads/x &&
  git -C "$tmp/repo.git" update-ref refs/heads/main "$(git rev-parse HEAD)" && git -C "$tmp/repo.git" tag v0.1.0 main
printf '#!/bin/sh\ntouch "%s/copying"\nuntil [ -e "%s/answers" ]; do sleep 0.1; done\n' "$tmp" "$tmp" >"$tmp/github.git/hooks/pre-receive"
chmod +x "$tmp/github.git/hooks/pre-receive"
echo k >k && git add k && git commit -qm "fix: k"
sha=$(git rev-parse HEAD)
timeout 90 git push "$tmp/repo.git" "HEAD:refs/queue/$sha" >"$tmp/k.out" 2>&1 &
k=$!
until [ -e "$tmp/copying" ] || ! kill -0 $k 2>/dev/null; do sleep 0.1; done
moved=$(main_of "$tmp/repo.git")
pkill -KILL -f "crate queue $tmp/repo.git run"
touch "$tmp/answers"
wait $k
settle
checks=$(jq -s '[.[] | select(.layer == "check" and .step == "total")] | length' "$tmp/repo.git/crate/log.jsonl")
if [ "$moved" = "$sha" ] && grep -q "crate: landed ${sha:0:12} as ${sha:0:12}" "$tmp/k.out" && [ "$checks" = 1 ] &&
  [ "$(main_of "$tmp/github.git")" = "$sha" ] && [ "$(git -C "$tmp/github.git" rev-parse -q --verify v0.1.1)" = "$sha" ]; then
  ok "a worker killed just after main moved: the land still gets its answer, its copy and its version"
else not_ok "a worker killed just after main moved: the land still gets its answer, its copy and its version" "moved: $moved want: $sha checks: $checks
github: $(main_of "$tmp/github.git") $(git -C "$tmp/github.git" tag | tr '\n' ' ')
$(cat "$tmp/k.out")"; fi

# -o crate.wait=no: the push returns once the change is in the queue, and the change lands after
setup
echo c >c && git add c && git commit -qm c
sha=$(git rev-parse HEAD)
start=$(date +%s)
out=$(queue)
took=$(($(date +%s) - start))
settle
if grep -q "is in the queue" <<<"$out" && ! grep -q "crate: landed" <<<"$out" && [ "$took" -lt 3 ] &&
  [ "$(main_of "$tmp/repo.git")" = "$sha" ]; then
  ok "crate.wait=no returns once queued, and the change lands after"
else not_ok "crate.wait=no returns once queued, and the change lands after" "took=${took}s main=$(main_of "$tmp/repo.git")
$out"; fi

# a check past its limit is stopped and the change not landed; the next land is not held by it
setup
printf 'crate = "5"\nimage = "%s"\ntimeout = "3"\n' "$just" >crate.toml
touch slow && git add -A && git commit -qm hang
before=$(main_of "$tmp/repo.git")
start=$(date +%s)
out=$(land)
took=$(($(date +%s) - start))
if [ "$(main_of "$tmp/repo.git")" = "$before" ] && grep -q "ran past its limit of 3s" <<<"$out" &&
  grep -q "crate: not landed" <<<"$out" && [ "$took" -lt 25 ]; then
  ok "a check past its limit is stopped, and the change not landed"
else not_ok "a check past its limit is stopped, and the change not landed" "took=${took}s
$out"; fi
git reset -q --hard "$before"
echo d >d && git add d && git commit -qm d
if grep -q "crate: landed" <<<"$(land)"; then ok "the next land is not held by the stopped check"
else not_ok "the next land is not held by the stopped check"; fi

# image "dev": the check runs in crate's own dev image of the change, which is on this machine:
# here its copy, tagged by hand, so the test builds nothing
setup
printf 'crate = "5"\nname = "repo"\nimage = "dev"\n\n[dev]\nimage = "localhost/crate-test-dev"\ninputs = ["Containerfile"]\ncontainerfile = "Containerfile"\n' >crate.toml
echo "FROM $just" >Containerfile
git add -A && git commit -qm dev
dev="localhost/crate-test-dev:$("$root/bin/crate" dev-image hash)"
"$engine" tag "$just" "$dev"
out=$(land)
"$engine" rmi -f "$dev" >/dev/null 2>&1
if [ "$(main_of "$tmp/repo.git")" = "$(git rev-parse HEAD)" ] && grep -q "image [0-9]*s," <<<"$out"; then
  ok "image dev: the check runs in crate's dev image of the change"
else not_ok "image dev: the check runs in crate's dev image of the change" "$out"; fi

# image "dev" in a repo that does not declare itself: no name, or no [dev] inputs. crate guesses neither, so the
# change is not landed, with the key it lacks
for row in 'no name|crate = "5"\nimage = "dev"\n\n[dev]\ninputs = ["Containerfile"]\ncontainerfile = "Containerfile"\n|needs name' \
  'no [dev] inputs|crate = "5"\nname = "repo"\nimage = "dev"\n|needs [dev] inputs'; do
  IFS='|' read -r what toml says <<<"$row"
  setup
  before=$(main_of "$tmp/repo.git")
  printf '%b' "$toml" >crate.toml
  echo "FROM $just" >Containerfile
  git add -A && git commit -qm "dev, $what"
  out=$(land)
  if [ "$(main_of "$tmp/repo.git")" = "$before" ] && grep -qF "$says" <<<"$out" && grep -q "crate: not landed" <<<"$out"; then
    ok "image dev with $what: the change is not landed, and says it $says"
  else not_ok "image dev with $what: the change is not landed, and says it $says" "$out"; fi
done

# a run's checkout that git cannot use (a lock a killed run left) is made again, and the land goes through
setup
echo e >e && git add e && git commit -qm e
land >/dev/null
for wt in "$tmp"/repo.git/worktrees/*; do touch "$wt/index.lock"; done
echo f >f && git add f && git commit -qm f
out=$(land)
if [ "$(main_of "$tmp/repo.git")" = "$(git rev-parse HEAD)" ] && grep -q "crate: landed" <<<"$out"; then
  ok "a broken run checkout is made again, and the land goes through"
else not_ok "a broken run checkout is made again, and the land goes through" "$out
$(cat "$tmp/repo.git/crate/worker.log")"; fi

tags_of() { git -C "$1" tag | tr '\n' ' '; }

# push_tags <tag>...: tag HEAD with each and push it alone to the server. Prints the tags the server took.
push_tags() {
  local t
  for t in "$@"; do
    git tag "$t"
    git push "$tmp/repo.git" "$t" >/dev/null 2>&1
  done
  tags_of "$tmp/repo.git"
}

# a version tag is refused on every repo, whatever its settings say: one that ships a package folder, one that ships
# nothing. Each row is a tag shape release counts from: full, short, prerelease, a folder's.
setup
printf 'crate = "5"\nimage = "%s"\nship = "source"\npackages = ". it"\n' "$just" >crate.toml
mkdir it && touch it/a
git add -A && git commit -qm "chore: ship"
land >/dev/null
got=$(push_tags v1.2.3 v2 v2.0.0-rc.1 it-v0.3.0)
if [ -z "$got" ] && [ -z "$(tags_of "$tmp/github.git")" ]; then ok "a repo that ships refuses version tags, and they are on neither server"
else not_ok "a repo that ships refuses version tags, and they are on neither server" "repo: $got"; fi

setup
got=$(push_tags v1.2.3 v2 v2.0.0-rc.1 it-v0.3.0 my-app-v1.0.0)
if [ -z "$got" ] && [ -z "$(tags_of "$tmp/github.git")" ]; then ok "a repo that ships nothing refuses version tags, and they are on neither server"
else not_ok "a repo that ships nothing refuses version tags, and they are on neither server" "repo: $got"; fi

# the refusal's words: only crate makes version tags, and the command for a first version, on crate's lines
setup
git tag v4.0.0
out=$(git push "$tmp/repo.git" v4.0.0 2>&1)
reasons=$(grep 'crate: ' <<<"$out")
if grep -qi 'only crate makes' <<<"$reasons" && grep -Eq 'git( -C [^ ]+)? tag [^ ]+' <<<"$reasons"; then
  ok "the refusal says only crate makes version tags, and gives the command that sets a first version"
else not_ok "the refusal says only crate makes version tags, and gives the command that sets a first version" "$out"; fi

# a version tag pushed with a change refuses the whole push: nothing enters the queue
echo more >extra && git add extra && git commit -qm "chore: extra"
git tag v3.0.0
out=$(git push "$tmp/repo.git" "HEAD:refs/queue/$(git rev-parse HEAD)" v3.0.0 2>&1)
rc=$?
if [ "$rc" -ne 0 ] && [ -z "$(git -C "$tmp/repo.git" for-each-ref refs/queue/)" ] && [ -z "$(tags_of "$tmp/repo.git")" ]; then
  ok "a version tag pushed with a change refuses the whole push"
else not_ok "a version tag pushed with a change refuses the whole push" "rc=$rc
$out"; fi
git tag -d v3.0.0 v4.0.0 >/dev/null

# a tag of any other name is not touched
got=$(push_tags nightly v-1 version1 it-vnext rc-2)
if [ "$got" = "it-vnext nightly rc-2 v-1 version1 " ]; then ok "a tag that is no version is kept"
else not_ok "a tag that is no version is kept" "repo: $got"; fi

# crate's own tags, made in the bare repo by release, are not touched: the version follows a land, and goes to github
setup
printf 'crate = "5"\nimage = "%s"\nship = "source"\n' "$just" >crate.toml
git add -A && git commit -qm "chore: ship"
land >/dev/null
git -C "$tmp/repo.git" tag v0.1.0 main
echo x >>verdict.note && git add verdict.note && git commit -qm "feat: one"
out=$(land)
if grep -q "crate: landed" <<<"$out" && [ "$(tags_of "$tmp/repo.git")" = "v0.1.0 v0.1.1 " ] &&
  [ "$(tags_of "$tmp/github.git")" = "v0.1.0 v0.1.1 " ]; then
  ok "crate's own version tags are made and copied as before"
else not_ok "crate's own version tags are made and copied as before" "repo: $(tags_of "$tmp/repo.git") github: $(tags_of "$tmp/github.git")
$out"; fi

# the check is a workspace: it reaches its own service by name and its built app by its name, and leaves nothing but
# its kept volume
busybox=docker.io/library/busybox:latest
setup
mkdir -p web
cat >>crate.toml <<TOML
services = "pod.yaml"

[[apps]]
name = "web"
folder = "web"
TOML
cat >pod.yaml <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: WORKSPACE-postgres
spec:
  containers:
    - name: postgres
      image: $busybox
      command: ["sh", "-c", "echo service-up >/tmp/index.html; exec httpd -f -p 5432 -h /tmp"]
YAML
cat >web/app.yaml <<'YAML'
apiVersion: v1
kind: Pod
metadata:
  name: web
spec:
  containers:
    - name: web
      image: example.test/web:VERSION
      ports:
        - { name: web, containerPort: 8080 }
      livenessProbe:
        exec: { command: ["wget", "-qO-", "http://127.0.0.1:8080/"] }
YAML
printf 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: web\ndata: {}\n' >web/dev.yaml
cat >web/Containerfile <<DOCKER
FROM $busybox
CMD ["sh", "-c", "mkdir -p /tmp/www && echo built-app >/tmp/www/index.html && exec httpd -f -p 8080 -h /tmp/www"]
DOCKER
four <<'SH'
echo "service says $(wget -qO- http://postgres:5432/)"
echo "app says $(wget -qO- http://web:8080/)"
SH
git add -A && git commit -qm "chore: a service and an app"
out=$(land)
if [ "$(main_of "$tmp/repo.git")" = "$(git rev-parse HEAD)" ] && grep -q "service says service-up" <<<"$out" &&
  grep -q "app says built-app" <<<"$out"; then
  ok "the check reaches its service by name and its built app by its name"
else not_ok "the check reaches its service by name and its built app by its name" "$out"; fi
left=$( { "$engine" ps -a --format '{{.Names}}'; "$engine" pod ls --format '{{.Name}}'
  "$engine" network ls --format '{{.Name}}'; } | grep '^crate-repo-check' | tr '\n' ' ')
if [ -z "$left" ] && "$engine" volume exists crate-repo-check-0-node-modules; then
  ok "the check leaves nothing but its kept volume"
else not_ok "the check leaves nothing but its kept volume" "left: $left"; fi

# refused <what> <steps> <text>...: HEAD does not land, its check has those steps, and the push says each text
refused() {
  local what=$1 want=$2 before text missing=
  shift 2
  before=$(main_of "$tmp/repo.git")
  out=$(land)
  for text in "$@"; do grep -qF -- "$text" <<<"$out" || missing="$missing [$text]"; done
  if [ -z "$missing" ] && [ "$(main_of "$tmp/repo.git")" = "$before" ] && [ "$(steps check)" = "$want" ]; then ok "$what"
  else not_ok "$what" "missing:$missing steps: $(steps check)
$out"; fi
}
ready="image:pass hold:pass tools:pass"

setup
cat >justfile <<'JUST'
format:
    @echo "a.py is not formatted"; exit 1
lint:
    no-such-linter
types:
    @echo ran types
test:
    @echo "crate-step: test:a.sh 1.0 pass"
JUST
git commit -qam "red"
refused "each command runs when one before it failed, and the refusal names the first that did" \
  "$ready format:fail lint:fail types:pass test:a.sh:pass test:pass total:fail" \
  "crate: it failed at format: a.py is not formatted" "no-such-linter: " "crate: not landed"

setup
sed -i '/^types/d; s/^lint:/lint-all:/' justfile && git commit -qam "two short"
refused "a justfile that lacks some of the four is refused by their names, before anything is made" "total:fail" \
  "the justfile has no recipe for lint, types"

setup
mkdir scripts && echo true >scripts/check.sh && git add -A && git commit -qm "a check.sh"
refused "a scripts/check.sh is refused beside the four, before anything is made" "total:fail" \
  "scripts/check.sh is there" "and remove it"

setup
printf 'crate = "5"\nimage = "%s"\n' "$alpine" >crate.toml && git commit -qam "no just"
refused "an image with no just is the change's fault, and the refusal says so" \
  "$ready format:fail lint:fail types:fail test:fail total:fail" "crate: it failed at format: " "executable file \`just\` not found"

setup
sed -i 's/^lint:/lint:\n    @sleep 60/' justfile && echo 'timeout = "3"' >>crate.toml && git commit -qam "slow"
refused "the four share the check's limit, and none starts after it" "$ready format:pass lint:fail total:fail" \
  "crate: it failed at lint: the check ran past its limit of 3s"

# a podman that fails once, between two of the commands
mkdir "$tmp.bin"
cat >"$tmp.bin/podman" <<SH
#!/bin/sh
case "\$*" in *" just types") if rm "$tmp.fails" 2>/dev/null; then echo "Error: the store is gone" >&2; exit 125; fi ;; esac
exec "$engine_dir/bin/podman" "\$@"
SH
chmod +x "$tmp.bin/podman"
PATH=$tmp.bin:$PATH
setup
echo a >a && git add a && git commit -qm a && touch "$tmp.fails"
out=$(land)
if grep -q "crate: landed" <<<"$out" && grep -q "format [0-9]*s, lint [0-9]*s, types [0-9]*s (error); total [0-9]*s, error" <<<"$out" &&
  [ "$(steps check)" = "$ready format:pass lint:pass types:pass test:pass total:pass" ]; then
  ok "a podman that fails between two commands ends them, and the change is checked again, and lands"
else not_ok "a podman that fails between two commands ends them, and the change is checked again, and lands" "steps: $(steps check)
$out"; fi
setup
sed -i 's/^format:/format:\n    @echo unformatted; exit 1/' justfile && git commit -qam "red" && touch "$tmp.fails"
refused "a change that failed before podman did is refused" "$ready format:fail lint:pass types:error total:fail" \
  "crate: it failed at format: unformatted"
settle # its worker still asks that podman
rm -r "$tmp.bin"
PATH=${PATH#"$tmp.bin:"} # the engine's own is first again, as its end expects

# the README says how a first version is set
if grep -Eq 'git( -C [^ ]+)? tag ' "$repo/README.md"; then ok "the README gives the command that sets a first version"
else not_ok "the README gives the command that sets a first version"; fi

echo "1..$n"
exit "$failed"
