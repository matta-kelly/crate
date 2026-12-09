#!/usr/bin/env bash
# The tests of the npm ship (ship = "npm") and the workflows rule, on real git and the real engine: a check whose run
# makes a version packs the package with it, in the tools member, after its own prepack, and keeps the tarball; a pack
# that fails refuses the change; a run that makes no version packs nothing; and a change that adds a workflow that
# builds on GitHub does not land, while the publish-only shape does.
set -uo pipefail
root=${CRATE_ROOT:-$(dirname "$(dirname "$(readlink -f "$0")")")} # the install to test: the built layout
node=docker.io/library/node:22-alpine@sha256:4e5e4d771c83a7427bf92fa7706b43a3bb0e0374ff2583319a4af2e46e05e694
tmp=$(mktemp -d)
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
export XDG_CONFIG_HOME=$tmp/config # no GitHub App login: the attach to GitHub's release fails, recorded, and is not tested here
engine=${CRATE_ENGINE:-podman}
trap sweep EXIT
# shellcheck source=test/lib.sh
. "$(dirname "$(readlink -f "$0")")/lib.sh"

# a repo on crate whose versions go to npm, its package built by its prepack, and a client in it
mkdir -p "$tmp/gh" && git init -q --bare -b main "$tmp/gh/repo.git"
"$root/bin/crate" init "$tmp/repo.git" "$tmp/gh/repo.git" >/dev/null
git init -q -b main "$tmp/client" && cd "$tmp/client" || exit 1
mkdir -p scripts src
printf 'crate = "5"\nimage = "%s"\nship = "npm"\n' "$node" >crate.toml
cat >package.json <<'JSON'
{
  "name": "thing",
  "version": "0.0.0-development",
  "files": ["dist"],
  "scripts": { "prepack": "mkdir -p dist && cp src/index.js dist/index.js" }
}
JSON
echo 'export const one = 1;' >src/index.js
printf '#!/bin/sh\necho "check passed"\n' >scripts/check.sh && chmod +x scripts/check.sh
git add -A && git commit -qm "chore: start" && seed
git -C "$tmp/repo.git" tag v0.1.0 main

# a feat: the check packs 0.1.1, its prepack's build in it, and keeps it by the land's commit and the tag
echo 'export const two = 2;' >>src/index.js && git add -A && git commit -qm "feat: two" && out=$(land)
settle
kept="$tmp/repo.git/crate/npm/kept/$(main_of "$tmp/repo.git")-v0.1.1/thing-0.1.1.tgz"
facts=$(tar -xzOf "$kept" package/package.json 2>&1 | grep '"version"'; tar -xzOf "$kept" package/dist/index.js 2>&1)
if grep -q "crate: landed" <<<"$out" && grep -q "crate: packed thing-0.1.1.tgz" <<<"$out" &&
  [ "$facts" = $'  "version": "0.1.1",\nexport const one = 1;\nexport const two = 2;' ]; then
  ok "a change that makes a version packs it in the check, with its version and its prepack's build, and keeps it"
else not_ok "a change that makes a version packs it in the check, with its version and its prepack's build, and keeps it" \
  "$out; $facts"; fi

# a chore makes no version, and packs nothing
echo note >other && git add -A && git commit -qm "chore: other" && out=$(land)
if grep -q "crate: landed" <<<"$out" && ! grep -q "crate: packing" <<<"$out"; then
  ok "a change that makes no version packs nothing"
else not_ok "a change that makes no version packs nothing" "$out"; fi

# a prepack that fails refuses the change, which does not land
sed -i 's/"prepack": "/"prepack": "false \&\& /' package.json && git add -A && git commit -qm "fix: broken" && out=$(land)
if grep -q "crate: not landed" <<<"$out" && grep -q "the package . did not pack" <<<"$out"; then
  ok "a package that does not pack refuses the change"
else not_ok "a package that does not pack refuses the change" "$out"; fi
git reset -q --hard HEAD~1

# a workflow that builds on GitHub is refused; the publish-only shape lands
mkdir -p .github/workflows
printf 'on: push\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v4\n      - run: npm test\n' \
  >.github/workflows/ci.yml
git add -A && git commit -qm "ci: test on GitHub" && out=$(land)
if grep -q "crate: not landed" <<<"$out" && grep -q ".github/workflows/ci.yml does more than publish" <<<"$out"; then
  ok "a change that adds a workflow that builds or checks on GitHub does not land"
else not_ok "a change that adds a workflow that builds or checks on GitHub does not land" "$out"; fi
git reset -q --hard HEAD~1
mkdir -p .github/workflows
cat >.github/workflows/publish.yml <<'YML'
on:
  release:
    types: [published]
jobs:
  publish:
    runs-on: ubuntu-latest
    permissions:
      id-token: write
    steps:
      - uses: actions/setup-node@v4
        with:
          node-version: 24
      - run: gh release download "$TAG" --pattern '*.tgz'
        env:
          GH_TOKEN: ${{ github.token }}
          TAG: ${{ github.event.release.tag_name }}
      - run: npm publish ./*.tgz --provenance
YML
git add -A && git commit -qm "ci: publish from the release" && out=$(land)
if grep -q "crate: landed" <<<"$out"; then
  ok "a change that adds the publish-only workflow lands"
else not_ok "a change that adds the publish-only workflow lands" "$out"; fi
settle

echo "1..$n"
exit "$failed"
