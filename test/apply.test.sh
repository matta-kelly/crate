#!/usr/bin/env bash
# The tests of crate apply, on real git: a declaration makes each repo's bare repo, with crate's hooks and its copy to
# a stand-in GitHub, and seeds a new repo's main from it. Run again, it changes nothing.
set -uo pipefail
root=${CRATE_ROOT:-$(dirname "$(dirname "$(readlink -f "$0")")")}  # the install to test: the built layout
tmp=$(mktemp -d)
export XDG_STATE_HOME="$tmp/.state" # crate's machine state is the suite's own
export CRATE_JOURNAL=off # the suite's repos are not the server's: their record stays out of the journal
export CRATE_LOGS="$tmp.logs" # the logs' root is the suite's own (dazoo makes /var/log/crate on a node)
mkdir -p "$CRATE_LOGS"
export CRATE_EVENTS="$tmp/.events" # nor its events: a watcher of the real ones would start on a test's publish
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
trap 'rm -rf "$tmp" "$tmp.logs"' EXIT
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
  echo "#   ${2:-}"
}

for r in a b; do
  git init -q --bare -b main "$tmp/github/$r.git"
  git -C "$tmp/github/$r.git" commit-tree -m one "$(git -C "$tmp/github/$r.git" hash-object -w -t tree /dev/null)" >"$tmp/$r.sha"
  git -C "$tmp/github/$r.git" update-ref refs/heads/main "$(cat "$tmp/$r.sha")"
done
conf="GIT_HOME=$tmp/git
GITHUB_BASE=$tmp/github
REPOS=\"a b\""

out=$("$root/bin/crate" apply - <<<"$conf" 2>&1)
if [ "$(git -C "$tmp/git/a.git" config core.hooksPath)" = "$root/hooks" ] && [ "$(git -C "$tmp/git/b.git" config receive.advertisePushOptions)" = true ]; then
  ok "each repo gets a bare repo with crate's hooks"
else not_ok "each repo gets a bare repo with crate's hooks" "$out"; fi

# A machine's install is a version folder behind a link (/usr/local/lib/crate/current): the hooks are the link's, so
# they follow the install to its next version. A link to the binary alone (~/.local/bin/crate) is the install it names.
mkdir -p "$tmp/lib/crate" "$tmp/bin"
cp -r "$root" "$tmp/lib/crate/v1"
ln -s v1 "$tmp/lib/crate/current"
ln -s "$tmp/lib/crate/v1/bin/crate" "$tmp/bin/crate"
"$tmp/lib/crate/current/bin/crate" apply - <<<"GIT_HOME=$tmp/linked
GITHUB_BASE=$tmp/github
REPOS=a" >/dev/null 2>&1
PATH="$tmp/bin:$PATH" crate apply - <<<"GIT_HOME=$tmp/bylink
GITHUB_BASE=$tmp/github
REPOS=a" >/dev/null 2>&1
if [ "$(git -C "$tmp/linked/a.git" config core.hooksPath)" = "$tmp/lib/crate/current/hooks" ] &&
  [ "$(git -C "$tmp/bylink/a.git" config core.hooksPath)" = "$tmp/lib/crate/v1/hooks" ]; then
  ok "the hooks are the install's by the path crate was run by: a link to the install stays the link"
else not_ok "the hooks are the install's by the path crate was run by: a link to the install stays the link" \
  "linked: $(git -C "$tmp/linked/a.git" config core.hooksPath), by a link to the binary: $(git -C "$tmp/bylink/a.git" config core.hooksPath)"; fi

if [ "$(git -C "$tmp/git/a.git" rev-parse main)" = "$(cat "$tmp/a.sha")" ] && grep -q "a seeded" <<<"$out"; then
  ok "a new repo's main is seeded from GitHub's"
else not_ok "a new repo's main is seeded from GitHub's" "$out"; fi

if [ "$(git -C "$tmp/git/b.git" remote get-url github)" = "$tmp/github/b.git" ]; then ok "its copy to GitHub is set"
else not_ok "its copy to GitHub is set"; fi

out=$("$root/bin/crate" apply - <<<"$conf" 2>&1)
if [ -z "$out" ]; then ok "run again, it says nothing and changes nothing"
else not_ok "run again, it says nothing and changes nothing" "$out"; fi

conf="GIT_HOME=$tmp/git
GITHUB_BASE=$tmp/github
REPOS=\"a missing\""
if out=$("$root/bin/crate" apply - <<<"$conf" 2>&1); then
  not_ok "a repo GitHub cannot give fails the apply, and says why" "$out"
elif grep -q "missing has no main" <<<"$out"; then ok "a repo GitHub cannot give fails the apply, and says why"
else not_ok "a repo GitHub cannot give fails the apply, and says why" "$out"; fi

echo "1..$n"
exit "$failed"
