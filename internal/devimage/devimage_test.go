package devimage_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/machine"
)

// A stand-in podman and skopeo first on PATH. Each appends its arguments as one line to $T/calls. The registry
// ($T/registry) and the store ($T/local) start empty, so a build is needed. A pull fails unless $PULLS is set. A
// listing of the store (images) fails, as crate never makes one; image exists fails with $EXISTS_ERR when it is set.
const podmanStub = `#!/usr/bin/env bash
echo "podman $*" >>"$T/calls"
# the store's lock: while $T/lock is there, a call that reads the store or moves a name in it waits, as podman does
case $1$2 in imageexists|imagerm|tag*) while [ -e "$T/lock" ]; do sleep 0.1; done ;; esac
case $1$2 in imagerm) while [ "$3" = "$LOCKRM" ] && [ -e "$T/lockrm" ]; do sleep 0.1; done ;; esac
case $1 in
build) tag=; while [ $# -gt 0 ]; do [ "$1" = -t ] && tag=$2; shift; done; echo "$tag" >>"$T/local" ;;
tag) echo "$3" >>"$T/local" ;;
push) ref=${!#}; echo "$ref sha256:$(echo "$ref" | sha256sum | cut -c1-64)" >>"$T/registry" ;;
images) echo "crate must never list the store" >&2; exit 99 ;;
pull) [ -n "$PULLS" ] || exit 1; echo "$2" >>"$T/local" ;;
image) case $2 in
  exists) [ -z "$EXISTS_ERR" ] || { echo "$EXISTS_ERR" >&2; exit 125; }; grep -qxF -- "$3" "$T/local" ;;
  rm) grep -vxF -- "$3" "$T/local" >"$T/local.new"; mv "$T/local.new" "$T/local" ;;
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
		mode := os.FileMode(0o644)
		if strings.HasSuffix(p, ".sh") {
			mode = 0o755
		}
		must(t, os.WriteFile(full, []byte(c), mode))
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-qm", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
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

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func buildLine(t *testing.T, calls string) string {
	t.Helper()
	b, err := os.ReadFile(calls)
	must(t, err)
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "podman build") {
			return l
		}
	}
	t.Fatalf("expected a podman build in the calls, got\n%s", b)
	return ""
}

// The build runs in the slice of the placement its caller gives, and in none with none.
func TestTheBuildTakesItsPlacementFromItsCaller(t *testing.T) {
	rows := []struct {
		name      string
		placement machine.Placement
		wantFlag  string // "" for none
	}{
		{"a slice", "crate-work.slice", "--cgroup-parent=crate-work.slice"},
		{"another slice", "user-1000.slice/crate-build-7.slice", "--cgroup-parent=user-1000.slice/crate-build-7.slice"},
		{"none", "", ""},
	}
	verbs := []struct {
		name string
		do   func(o devimage.Options, p machine.Placement) (string, error)
	}{{"Local", func(o devimage.Options, p machine.Placement) (string, error) {
		tag, _, err := devimage.Local(context.Background(), o, p)
		return tag, err
	}}}
	for _, verb := range verbs {
		for _, row := range rows {
			t.Run(verb.name+" with "+row.name, func(t *testing.T) {
				root, calls := given(t)
				var stderr bytes.Buffer
				got, err := verb.do(devimage.Options{Root: root, Stderr: &stderr}, row.placement)
				if err != nil || got == "" {
					t.Fatalf("expected a tag or a ref and no error, got %q, %v\n%s", got, err, stderr.String())
				}
				line := buildLine(t, calls)
				if row.wantFlag == "" {
					if strings.Contains(line, "--cgroup-parent") {
						t.Errorf("with no placement: expected no --cgroup-parent, got %q", line)
					}
				} else if !strings.Contains(" "+line+" ", " "+row.wantFlag+" ") {
					t.Errorf("expected the build to hold the argument %q, got %q", row.wantFlag, line)
				}
			})
		}
	}
}

// Local says how it got the image: a build when nothing has it, the machine's copy after, a pull when the registry
// has it.
func TestLocalSaysWhereTheImageCameFrom(t *testing.T) {
	root, _ := given(t)
	o := devimage.Options{Root: root, Stderr: &bytes.Buffer{}}
	for _, want := range []devimage.Source{devimage.Built, devimage.Stored} {
		if _, got, err := devimage.Local(context.Background(), o, ""); err != nil || got != want {
			t.Errorf("expected %q, got %q, %v", want, got, err)
		}
	}
	root, _ = given(t)
	t.Setenv("PULLS", "1")
	if _, got, err := devimage.Local(context.Background(), devimage.Options{Root: root, Stderr: &bytes.Buffer{}}, ""); err != nil || got != devimage.Pulled {
		t.Errorf("expected %q, got %q, %v", devimage.Pulled, got, err)
	}
}

// The placement is for the build alone: no other call of the image names a cgroup.
func TestOnlyTheBuildNamesTheSlice(t *testing.T) {
	root, calls := given(t)
	var stderr bytes.Buffer
	if got, _, err := devimage.Local(context.Background(), devimage.Options{Root: root, Stderr: &stderr}, "crate-work.slice"); err != nil || got == "" {
		t.Fatalf("expected a tag and no error, got %q, %v\n%s", got, err, stderr.String())
	}
	b, err := os.ReadFile(calls)
	must(t, err)
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "crate-work.slice") && !strings.HasPrefix(l, "podman build") {
			t.Errorf("a call other than the build names the slice: %q", l)
		}
	}
}
