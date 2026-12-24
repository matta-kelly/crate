package devimage_test

// How Local gets a dev image: the machine's copy, else a pull, else a build that must pass its smoke.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/machine"
)

const (
	image  = "ghcr.io/matta-kelly/que-pasa-dev"
	inputs = "\n[dev]\ninputs = [\".crate/pod.yaml\", \".crate/Containerfile\", \"package-lock.json\"]\n"
	setup  = "\n[tools]\nsetup = \"npm ci\"\n"
	smoke  = "sh -c mkdir -p /tmp/test && tar -x -C /tmp/test && cd /tmp/test && npm ci"
)

// declares commits this as the checkout's crate.toml, after its name.
func declares(t *testing.T, root, rest string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(root, "crate.toml"), []byte("crate = \"5\"\nname = \"que-pasa\"\n"+rest), 0o644))
	git(t, root, "commit", "-qam", "declare")
}

// made is one Local: what it gave, what it said, and the calls it made.
type made struct {
	tag    string
	source devimage.Source
	err    error
	said   string
	calls  string
}

func local(t *testing.T, root string, in machine.Placement) made {
	t.Helper()
	calls := filepath.Join(os.Getenv("T"), "calls")
	must(t, os.WriteFile(calls, nil, 0o644))
	var said bytes.Buffer
	tag, source, err := devimage.Local(context.Background(), devimage.Options{Root: root, Stderr: &said}, in)
	return made{tag, source, err, said.String(), read(t, calls)}
}

func store(t *testing.T) string { return read(t, filepath.Join(os.Getenv("T"), "local")) }

// With no copy here and none in the registry, Local builds a candidate, smokes it with [tools] setup and no network,
// confined as the tools member is, and only then gives it its tag. It pushes nothing: only the queue writes the registry.
// The build and the smoke are in the slice the caller gives; a pull and the rest name none.
func TestLocalBuildsSmokesAndTagsWhenNothingHasTheImage(t *testing.T) {
	for _, in := range []machine.Placement{"", "crate-work-build.slice"} {
		root, _ := given(t)
		declares(t, root, inputs+setup)
		got := local(t, root, in)
		if got.err != nil || got.source != devimage.Built || !strings.HasPrefix(got.tag, image+":") {
			t.Fatalf("expected a tag of %s, built, got %q, %q, %v\n%s", image, got.tag, got.source, got.err, got.said)
		}
		parent := ""
		if in != "" {
			parent = "--cgroup-parent=" + string(in) + " "
		}
		candidate := got.tag + "-candidate"
		want := regexp.MustCompile("^podman image exists " + got.tag + "\npodman pull " + got.tag +
			"\npodman build --no-hostname " + parent + `-f \.crate/Containerfile -t ` + candidate + ` /\S+/crate-image-\d+` +
			"\npodman run -i --rm --network none --pull never --cap-drop=all --cap-add=DAC_OVERRIDE --cap-add=FOWNER --cap-add=SETFCAP " +
			`--security-opt=no-new-privileges --pids-limit=2048 --memory=\d+ --memory-swap=\d+ ` + parent + candidate + " " + regexp.QuoteMeta(smoke) +
			"\npodman tag " + candidate + " " + got.tag + "\npodman image rm " + candidate + "\n$")
		if !want.MatchString(got.calls) {
			t.Errorf("in %q: expected calls that match\n%s\ngot\n%s", in, want, got.calls)
		}
		if !strings.Contains(got.said, "STEP 1") {
			t.Errorf("expected the build's output given to the caller, got %q", got.said)
		}
		if again := local(t, root, in); again.source != devimage.Stored || again.tag != got.tag || again.calls != "podman image exists "+got.tag+"\n" {
			t.Errorf("again: expected the machine's copy, and nothing fetched or made, got %+v", again)
		}
	}
}

// A repo with no [tools] setup has no smoke, and [dev] containerfile is what the build reads.
func TestTheBuildReadsTheDeclaredContainerfileAndNoSetupIsNoSmoke(t *testing.T) {
	root, _ := given(t)
	must(t, os.WriteFile(filepath.Join(root, "Other"), []byte("FROM scratch\n"), 0o644))
	git(t, root, "add", "Other")
	declares(t, root, "[dev]\ncontainerfile = \"Other\"\ninputs = [\"Other\"]\n")
	got := local(t, root, "")
	if got.err != nil || !strings.Contains(got.calls, "podman build --no-hostname -f Other -t ") || strings.Contains(got.calls, "podman run") {
		t.Errorf("expected a build of Other and no smoke, got %v\n%s", got.err, got.calls)
	}
}

// The tag is the hash of what the commit holds, so the build reads the commit: an edit that is not committed is not in the image.
func TestAnEditThatIsNotCommittedIsNotInTheImage(t *testing.T) {
	root, _ := given(t)
	must(t, os.WriteFile(filepath.Join(root, "package-lock.json"), []byte("edited\n"), 0o644))
	got := local(t, root, "")
	if built := read(t, filepath.Join(os.Getenv("T"), "built")); got.err != nil || got.source != devimage.Built || built != "c\n" {
		t.Errorf("expected a build of the lockfile as it is committed, got %q, %+v", built, got)
	}
}

func TestLocalPullsWhatTheRegistryHas(t *testing.T) {
	root, _ := given(t)
	t.Setenv("PULLS", "1")
	if got := local(t, root, ""); got.err != nil || got.source != devimage.Pulled || strings.Contains(got.calls, "podman build") {
		t.Errorf("expected a pull and no build, got %+v", got)
	}
}

// A step that fails names itself, with podman's own words, and leaves neither the image nor its candidate, so the next
// Local builds again. A pull that fails is said, and a build takes its place.
func TestAFailedStepIsNamedAndLeavesNoImage(t *testing.T) {
	for step, name := range map[string]string{"build": "podman build", "run": "the smoke", "tag": "podman tag"} {
		t.Run(step, func(t *testing.T) {
			root, _ := given(t)
			declares(t, root, inputs+setup)
			t.Setenv("FAIL", step)
			got := local(t, root, "")
			if got.err == nil || !strings.Contains(got.err.Error(), name) || !strings.Contains(got.said+got.err.Error(), "podman "+step+" exploded") {
				t.Errorf("expected an error that names %s, with podman's words, got %v\n%s", name, got.err, got.said)
			}
			if left := store(t); left != "" {
				t.Errorf("expected no image left, got %q", left)
			}
			t.Setenv("FAIL", "")
			if again := local(t, root, ""); again.err != nil || again.source != devimage.Built {
				t.Errorf("the next one: expected a build, got %+v", again)
			}
		})
	}
	root, _ := given(t)
	t.Setenv("FAIL", "pull")
	if got := local(t, root, ""); got.err != nil || got.source != devimage.Built || !strings.Contains(got.said, "podman pull exploded") {
		t.Errorf("a pull that fails: expected it said, and a build, got %+v", got)
	}
}

// A store that answers neither yes nor no fails the Local, with podman's words: it is no "no image here", which would pull or
// build one.
func TestLocalFailsWhenTheStoreDoes(t *testing.T) {
	root, _ := given(t)
	t.Setenv("EXISTS_ERR", "Error: cannot open the store")
	got := local(t, root, "")
	if got.err == nil || !strings.Contains(got.err.Error(), "cannot open the store") || strings.Contains(got.calls, "pull") || strings.Contains(got.calls, "build") {
		t.Errorf("expected podman's failure, and nothing fetched or made, got %v\n%s", got.err, got.calls)
	}
}

// A build and a smoke that never end are stopped at their limits, and say what waited.
func TestAStepPastItsLimitIsStoppedAndNamed(t *testing.T) {
	for step, row := range map[string]struct{ scale, name string }{"build": {"1800", "podman build"}, "run": {"600", "the smoke"}} {
		t.Run(step, func(t *testing.T) {
			root, _ := given(t)
			declares(t, root, inputs+setup)
			t.Setenv("HANG", step)
			t.Setenv("CRATE_LIMIT_SCALE", row.scale) // about a second
			start := time.Now()
			got := local(t, root, "")
			if got.err == nil || !regexp.MustCompile(row.name+`.*\d+m?s`).MatchString(got.err.Error()) {
				t.Errorf("expected an error that names %s and how long it waited, got %v", row.name, got.err)
			}
			if took := time.Since(start); took < 700*time.Millisecond || took > 15*time.Second {
				t.Errorf("expected about a second, got %v", took)
			}
		})
	}
}

// A new image takes no other with it: another workspace may be about to run in one, of whatever age.
func TestLocalDropsNoImage(t *testing.T) {
	root, _ := given(t)
	older := image + ":aaaaaaaaaaaaaaaa"
	ledger := filepath.Join(os.Getenv("XDG_STATE_HOME"), "crate", "dev-images")
	must(t, os.MkdirAll(filepath.Dir(ledger), 0o755))
	must(t, os.WriteFile(ledger, []byte(older+"\n"), 0o644))
	holds(t, older)
	got := local(t, root, "")
	if want := older + "\n" + got.tag + "\n"; got.err != nil || store(t) != want || read(t, ledger) != want {
		t.Errorf("expected the store and the ledger to hold\n%sgot %v\n%s and\n%s", want, got.err, store(t), read(t, ledger))
	}
}

// Two workspaces of one commit that need its image at once make it once: the one takes what the other made.
func TestTwoThatNeedOneImageMakeItOnce(t *testing.T) {
	root, calls := given(t)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, _, err := devimage.Local(context.Background(), devimage.Options{Root: root, Stderr: io.Discard}, "")
			errs <- err
		}()
	}
	must(t, errors.Join(<-errs, <-errs))
	if n := strings.Count(read(t, calls), "podman build"); n != 1 {
		t.Errorf("expected one build, got %d\n%s", n, read(t, calls))
	}
}

// An image that nobody used for a week goes, by the ledger and never from a listing of the store: but the one its repo used
// last, and one that a container uses, and what the store does not answer for is asked again by the next round.
func TestImagesGoByTheirLastUse(t *testing.T) {
	root, calls := given(t)
	mine := local(t, root, "").tag
	other := "ghcr.io/matta-kelly/basis-dev"
	old, used, busy, young, last := image+":aaaaaaaaaaaaaaaa", image+":bbbbbbbbbbbbbbbb", image+":eeeeeeeeeeeeeeee", other+":cccccccccccccccc", other+":dddddddddddddddd"
	ledger := filepath.Join(os.Getenv("XDG_STATE_HOME"), "crate", "dev-images")
	all := []string{mine, old, used, busy, young, last, image + ":main"}
	must(t, os.WriteFile(ledger, []byte(strings.Join(all[:6], "\n")+"\n"), 0o644))
	holds(t, all...)
	t.Setenv("IN_USE", used)
	must(t, os.WriteFile(filepath.Join(os.Getenv("T"), "lockrm"), nil, 0o644))
	t.Setenv("LOCKRM", busy)
	t.Setenv("CRATE_LIMIT_SCALE", "30")
	after := func(d time.Duration, act bool) string {
		t.Helper()
		var said bytes.Buffer
		must(t, devimage.Round(context.Background(), time.Now().Add(d), act, &said))
		return said.String()
	}
	// no use of them is known, so their week begins with the first round
	if said := after(0, true); said != "" || store(t) != strings.Join(all, "\n")+"\n" {
		t.Errorf("the first round: %s\n%s", said, store(t))
	}
	if said := after(6*24*time.Hour, true); said != "" {
		t.Errorf("after six days: %s", said)
	}
	must(t, devimage.Used(mine))
	must(t, devimage.Used(young))
	must(t, devimage.Used(last)) // it was used after young
	const week = 7*24*time.Hour + time.Minute
	said := after(week, false)
	if !strings.Contains(said, old+": nobody used it for a week: remove") || strings.Contains(said, mine) || strings.Contains(said, last) || strings.Contains(read(t, calls), "image rm "+old) {
		t.Errorf("a round that only says, after a week: %s", said)
	}
	after(week, true)
	if want := strings.Join([]string{mine, used, busy, last, image + ":main"}, "\n") + "\n"; store(t) != want {
		t.Errorf("after a week, expected\n%s got\n%s", want, store(t))
	}
	if want := strings.Join([]string{mine, used, busy, last}, "\n") + "\n"; read(t, ledger) != want {
		t.Errorf("expected the ledger\n%s got\n%s", want, read(t, ledger))
	}
	if strings.Contains(read(t, calls), "podman images") {
		t.Error("it listed the store")
	}
}
