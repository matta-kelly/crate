#!/usr/bin/env bash
# The tests of crate apply, on real git: a declaration makes each repo's bare repo, with crate's hooks and its copy to
# a stand-in GitHub, and seeds a new repo's main from it. Run again, it changes nothing.
set -uo pipefail
root=${CRATE_ROOT:-$(dirname "$(dirname "$(readlink -f "$0")")")}  # the install to test: the built layout
tmp=$(mktemp -d)
engine=none
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
# shellcheck source=test/lib.sh
. "$(dirname "$(readlink -f "$0")")/lib.sh"
trap sweep EXIT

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

# GitHub was down as main moved, and nothing lands after: crate apply copies main and its version, each once
git init -q -b main "$tmp/client" && cd "$tmp/client" || exit 1
printf 'crate = "5"\nship = "source"\n' >crate.toml
git add -A && git commit -qm "feat: one"
one=$(git rev-parse HEAD)
git commit -q --allow-empty -m "docs: two"
two=$(git rev-parse HEAD)
git init -q --bare -b main "$tmp/late/github/c.git"
git push -q "$tmp/late/github/c.git" "$one:refs/heads/main"
late="GIT_HOME=$tmp/late/git
GITHUB_BASE=$tmp/late/github
REPOS=c"
"$root/bin/crate" apply - <<<"$late" >/dev/null 2>&1
bare=$tmp/late/git/c.git
git -C "$bare" fetch -q "$tmp/client" "$two" && git -C "$bare" update-ref refs/heads/main "$two" && git -C "$bare" tag v0.1.0 "$one"
mv "$tmp/late/github" "$tmp/late/down"
down=$("$root/bin/crate" apply - <<<"$late" 2>&1)
mv "$tmp/late/down" "$tmp/late/github"
out=$("$root/bin/crate" apply - <<<"$late" 2>&1)
again=$("$root/bin/crate" apply - <<<"$late" 2>&1)
copies() { jq -r 'select(.layer == "mirror" and .step == "total") | .verdict' "$bare/crate/log.jsonl" | tr '\n' ' '; }
if [ "$(main_of "$tmp/late/github/c.git")" = "$two" ] && [ "$(git -C "$tmp/late/github/c.git" rev-parse -q --verify v0.1.0)" = "$one" ] &&
  [ "$(copies)" = "pass " ] && grep -q "c: GitHub does not say what it has" <<<"$down" && [ -z "$again" ]; then
  ok "crate apply copies the main and the version that GitHub missed, and copies nothing it has"
else not_ok "crate apply copies the main and the version that GitHub missed, and copies nothing it has" "copies: $(copies)
down: $down
back: $out
again: $again"; fi

# a commit that only GitHub's main has is a person's: crate says so, and writes over nothing
git checkout -q --detach "$one" && git commit -q --allow-empty -m "fix: on GitHub alone"
git push -q -f "$tmp/late/github/c.git" HEAD:refs/heads/main
out=$("$root/bin/crate" apply - <<<"$late" 2>&1)
if [ "$(main_of "$tmp/late/github/c.git")" = "$(git rev-parse HEAD)" ] && grep -q "c: GitHub's main .* is not on main here" <<<"$out" && [ "$(copies)" = "pass " ]; then
  ok "a GitHub main with a commit of its own is left as it is, and crate apply says so"
else not_ok "a GitHub main with a commit of its own is left as it is, and crate apply says so" "$out"; fi

echo "1..$n"
exit "$failed"
