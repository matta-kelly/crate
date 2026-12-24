package devimage_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A stand-in podman and skopeo first on PATH. Each appends its arguments as one line to $T/calls. The registry
// ($T/registry) and the store ($T/local) start empty, so a build is needed. A pull fails unless $PULLS is set. A
// listing of the store (images) fails, as crate never makes one; image exists fails with $EXISTS_ERR when it is set. The
// build keeps the lockfile of its context in $T/built. The
// subcommand $FAIL fails, $HANG never answers, and no one removes the image $IN_USE.
const podmanStub = `#!/usr/bin/env bash
echo "podman $*" >>"$T/calls"
[ "$1" != "$HANG" ] || exec sleep 60
[ "$1" != "$FAIL" ] || { echo "podman $1 exploded" >&2; exit 125; }
# the store's lock: while $T/lock is there, a call that reads the store or moves a name in it waits, as podman does
case $1$2 in imageexists|imagerm|tag*) while [ -e "$T/lock" ]; do sleep 0.1; done ;; esac
case $1$2 in imagerm) while [ "$3" = "$LOCKRM" ] && [ -e "$T/lockrm" ]; do sleep 0.1; done ;; esac
case $1 in
build) echo "STEP 1"; cat "${!#}/package-lock.json" >"$T/built"; tag=; while [ $# -gt 0 ]; do [ "$1" = -t ] && tag=$2; shift; done; echo "$tag" >>"$T/local" ;;
tag) echo "$3" >>"$T/local" ;;
push) ref=${!#}; echo "$ref sha256:$(echo "$ref" | sha256sum | cut -c1-64)" >>"$T/registry" ;;
images) echo "crate must never list the store" >&2; exit 99 ;;
pull) [ -n "$PULLS" ] || exit 1; echo "$2" >>"$T/local" ;;
image) case $2 in
  exists) [ -z "$EXISTS_ERR" ] || { echo "$EXISTS_ERR" >&2; exit 125; }; grep -qxF -- "$3" "$T/local" ;;
  rm) [ "$IN_USE" != "$3" ] || { echo "image used by a container" >&2; exit 2; }; grep -vxF -- "$3" "$T/local" >"$T/local.new"; mv "$T/local.new" "$T/local" ;;
  esac ;;
esac
`

const skopeoStub = `#!/usr/bin/env bash
echo "skopeo $*" >>"$T/calls"
if [ "$1" = copy ]; then
  n=$#; src=${@:$((n-1)):1}; dst=${!#}; src=${src#docker://}; dst=${dst#docker://}
  d=$(awk -v r="$src" '$1 == r {print $2}' "$T/registry" | tail -1)
  echo "$dst $d" >>"$T/registry"; exit 0
fi
ref=${!#}; ref=${ref#docker://}
d=$(awk -v r="$ref" '$1 == r {print $2}' "$T/registry" | tail -1)
[ -n "$d" ] || { echo "manifest unknown: $ref" >&2; exit 1; }
echo "$d"
`

// given: a checkout in a folder que-pasa with the three inputs and a crate.toml that declares them, and the stand-ins on
// PATH.
func given(t *testing.T) (root, calls string) {
	t.Helper()
	dir := t.TempDir()
	root = filepath.Join(dir, "que-pasa")
	files := map[string]string{
		".crate/pod.yaml": "a\n", ".crate/Containerfile": "b\n", "package-lock.json": "c\n",
		"crate.toml": "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\ninputs = [\".crate/pod.yaml\", \".crate/Containerfile\", \"package-lock.json\"]\n",
	}
	for p, c := range files {
		full := filepath.Join(root, p)
		must(t, os.MkdirAll(filepath.Dir(full), 0o755))
		must(t, os.WriteFile(full, []byte(c), 0o644))
	}
	git(t, root, "init", "-q", "-b", "main")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "init")
	bin := filepath.Join(dir, "bin")
	must(t, os.MkdirAll(bin, 0o755))
	must(t, os.WriteFile(filepath.Join(bin, "podman"), []byte(podmanStub), 0o755))
	must(t, os.WriteFile(filepath.Join(bin, "skopeo"), []byte(skopeoStub), 0o755))
	for _, n := range []string{"calls", "registry", "local"} {
		must(t, os.WriteFile(filepath.Join(dir, n), nil, 0o644))
	}
	t.Setenv("T", dir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state")) // the ledger of dev images is the test's own
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CRATE_MACHINE", filepath.Join(dir, "none.toml"))
	return root, filepath.Join(dir, "calls")
}

func git(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
