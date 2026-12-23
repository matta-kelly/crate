package main_test

// The tests of `crate dev-image`, ported from kinetic's templates/repo/scripts/dev-image.test.sh (the cases
// from `# --- hash ---` to `# --- usage ---`), and the cases the Go verb adds. They run the built binary,
// the way the merge queue and a workflow call it.

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// golden values for the fixture of helpers_test.go: the template's three inputs, each one fixed line
// (".crate/pod.yaml", ".crate/Containerfile" and "package-lock.json", each
// "<file name> fixture"), mode 100644. The hash is `git ls-tree -r HEAD -- <inputs> | sha256sum | cut -c1-16`
// of the tree entries, so one set of bytes gives one hash on every machine, whatever the author and date.
//
// Where they come from: the rule of kinetic's templates/repo/scripts/dev-image.sh `hash`, at lot commit
// 8e2589cb55dba221ace165a1a987cb01b11d123d (kinetic/templates/repo/scripts/dev-image.sh). The git blob
// ids of the three files, sha1("blob <size>\0<bytes>") for each, were worked out apart from git and the
// script, and put through the rule's listing and sha256. goldenA and goldenB are the same rule over
// the inputs a [dev] table lists: the Containerfile and package-lock.json (A); the Containerfile and
// README.md (B). The test reads no other repo and holds no copy of the script.
const (
	goldenA = "522b20296e8ac300"
	goldenB = "a5b291aa31d39d43"
)

const goldenRef = "ghcr.io/matta-kelly/que-pasa-dev@sha256:0000000000000000000000000000000000000000000000000000000000000007"

// --- hash ---

func TestHashIsStable(t *testing.T) {
	f := newFx(t, "que-pasa")
	first := f.dev(nil, "hash")
	second := f.dev(nil, "hash")
	if first.code != 0 {
		t.Fatalf("the exit: expected 0, got %s", first)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}\n$`).MatchString(first.out) {
		t.Errorf("the hash: expected 16 lowercase hex and a newline, got %q", first.out)
	}
	if first.out != second.out {
		t.Errorf("the second hash: expected %q, got %q", first.out, second.out)
	}
}

func TestHashFailsOnAMissingInput(t *testing.T) {
	f := newFx(t, "que-pasa")
	f.remove("package-lock.json")
	r := f.dev(nil, "hash")
	if r.code != 1 {
		t.Errorf("the exit: expected 1, got %s", r)
	}
	if !strings.Contains(r.err, "package-lock.json") || !hasReasonLine(r.err) {
		t.Errorf("stderr: expected a `crate:` line that names package-lock.json, got %q", r.err)
	}
	if r.out != "" {
		t.Errorf("stdout: expected nothing, got %q", r.out)
	}
}

func TestHashFollowsEachInput(t *testing.T) {
	f := newFx(t, "que-pasa")
	for _, in := range []string{".crate/pod.yaml", ".crate/Containerfile", "package-lock.json"} {
		before := f.hashNow()
		f.commit(in, in+" changed\n")
		after := f.hashNow()
		if before == after || after == "" {
			t.Errorf("the hash did not change with %s: before %q, after %q", in, before, after)
		}
	}
}

func TestHashIgnoresOtherFiles(t *testing.T) {
	f := newFx(t, "que-pasa")
	before := f.hashNow()
	f.commit("README.md", "more\n")
	if after := f.hashNow(); before == "" || after != before {
		t.Errorf("the hash: expected %q to stay, got %q", before, after)
	}
}

// local with no copy and no image in the registry builds, smokes and tags, and pushes nothing: only the queue writes
// the registry (gate/cache.go).
func TestLocalBuildsSmokesAndTagsWhenNothingHasTheImage(t *testing.T) {
	f := newFx(t, "que-pasa")
	r := f.dev(nil, "local")
	tag := image + ":" + goldenHash
	want := strings.Join([]string{
		"podman build --cgroup-parent=" + f.buildSlice() + " -f .crate/Containerfile -t " + tag + "-candidate .",
		"smoke " + tag + "-candidate: " + smokeCommand,
		"podman tag " + tag + "-candidate " + tag,
	}, "\n")
	if r.code != 0 {
		t.Fatalf("the exit: expected 0, got %s", r)
	}
	if got := f.callsMatching("podman build", "podman tag", "podman push", "smoke", "skopeo copy"); got != want {
		t.Errorf("the calls, in order: expected\n%s\ngot\n%s", want, got)
	}
	if !strings.Contains(f.calls(), "podman image rm "+tag+"-candidate") {
		t.Errorf("the calls: expected the candidate to be dropped, got\n%s", f.calls())
	}
	if r.out != tag+"\n" {
		t.Errorf("stdout: expected %q, got %q", tag, r.out)
	}
}

func TestAFailedSmokeTagsAndPushesNothing(t *testing.T) {
	f := newFx(t, "que-pasa")
	r := f.dev([]string{"SMOKE_EXIT=1"}, "local")
	if r.code != 1 {
		t.Errorf("the exit: expected 1, got %s", r)
	}
	for _, not := range []string{"podman tag", "podman push", "skopeo copy"} {
		if strings.Contains(f.calls(), not) {
			t.Errorf("the calls: expected no %q, got\n%s", not, f.calls())
		}
	}
}

// --- a failed smoke leaves no image ---

func TestAFailedSmokeLeavesNoImage(t *testing.T) {
	f := newFx(t, "que-pasa")
	tag := image + ":" + goldenHash
	env := []string{"SMOKE_EXIT=1"}
	local := f.dev(env, "local")
	if local.code != 1 || strings.Contains(f.local(), tag+"\n") {
		t.Errorf("after a failed local: expected exit 1 and no %s on this machine, got %s\nstore: %q", tag, local, f.local())
	}
	if strings.Contains(f.local(), tag+"-candidate") {
		t.Errorf("after it: expected no candidate on this machine, got %q", f.local())
	}
}

func TestAFailedSmokeDoesNotLeaveAGoodImage(t *testing.T) {
	f := newFx(t, "que-pasa")
	first := f.dev([]string{"SMOKE_EXIT=1"}, "local")
	second := f.dev([]string{"SMOKE_EXIT=0"}, "local")
	if first.code != 1 {
		t.Errorf("the first exit: expected 1, got %s", first)
	}
	if want := image + ":" + goldenHash + "\n"; second.code != 0 || second.out != want {
		t.Errorf("the second run: expected exit 0 and %q, got %s", want, second)
	}
	if n := count(f.calls(), "podman build"); n != 2 {
		t.Errorf("the builds: expected 2, got %d", n)
	}
	if n := len(lines(f.callsMatching("smoke "))); n != 2 {
		t.Errorf("the smokes: expected 2, got %d", n)
	}
}

// --- local ---

func TestLocalUsesTheMachinesCopy(t *testing.T) {
	f := newFx(t, "que-pasa")
	tag := image + ":" + goldenHash
	f.onMachine(tag)
	r := f.dev(nil, "local")
	if r.code != 0 || r.out != tag+"\n" {
		t.Errorf("expected exit 0 and %q, got %s", tag, r)
	}
	for _, not := range []string{"podman pull", "podman build"} {
		if strings.Contains(f.calls(), not) {
			t.Errorf("the calls: expected no %q, got\n%s", not, f.calls())
		}
	}
}

func TestLocalPullsFromGhcr(t *testing.T) {
	f := newFx(t, "que-pasa")
	tag := image + ":" + goldenHash
	f.inRegistry(tag, 4)
	r := f.dev(nil, "local")
	if r.code != 0 || r.out != tag+"\n" {
		t.Errorf("expected exit 0 and %q, got %s", tag, r)
	}
	if !strings.Contains(f.calls(), "podman pull "+tag) {
		t.Errorf("the calls: expected a pull of %s, got\n%s", tag, f.calls())
	}
	if strings.Contains(f.calls(), "podman build") {
		t.Errorf("the calls: expected no build, got\n%s", f.calls())
	}
}

// Once a new dev image is on the machine, the repo's images of other hashes that crate put there (its ledger) go, so
// the store keeps one per repo. One a container still uses stays, and so does any other tag or another repo's image.
// None of it is a listing of the store: the stand-in podman has none.
func TestLocalDropsTheReposOlderImages(t *testing.T) {
	f := newFx(t, "que-pasa")
	older, inUse := image+":aaaaaaaaaaaaaaaa", image+":bbbbbbbbbbbbbbbb"
	for _, tag := range []string{older, inUse, image + ":main", "ghcr.io/matta-kelly/basis-dev:cccccccccccccccc"} {
		f.onMachine(tag)
	}
	f.ledger(older, inUse)
	tag := image + ":" + goldenHash
	f.inRegistry(tag, 4)
	r := f.dev([]string{"IN_USE=" + inUse}, "local")
	if r.code != 0 || r.out != tag+"\n" {
		t.Fatalf("expected exit 0 and %q, got %s", tag, r)
	}
	store := f.local()
	for _, want := range []string{tag, inUse, image + ":main", "ghcr.io/matta-kelly/basis-dev:cccccccccccccccc"} {
		if !strings.Contains(store, want+"\n") {
			t.Errorf("the store: expected %s kept, got\n%s", want, store)
		}
	}
	if strings.Contains(store, older) {
		t.Errorf("the store: expected %s gone, got\n%s", older, store)
	}
	if strings.Contains(f.calls(), "podman images") {
		t.Errorf("the calls: expected no listing of the store, got\n%s", f.calls())
	}
	// the image already here: nothing is fetched, and nothing is dropped
	f.onMachine(older)
	if r := f.dev(nil, "local"); r.code != 0 || !strings.Contains(f.local(), older) {
		t.Errorf("a second local: expected nothing dropped, got %s\n%s", r, f.local())
	}
}

func TestLocalBuildsWhenNoOneHasIt(t *testing.T) {
	f := newFx(t, "que-pasa")
	tag := image + ":" + goldenHash
	r := f.dev(nil, "local")
	if r.code != 0 || r.out != tag+"\n" {
		t.Errorf("expected exit 0 and %q, got %s", tag, r)
	}
	calls := f.calls()
	for _, want := range []string{
		"podman build --cgroup-parent=" + f.buildSlice() + " -f .crate/Containerfile -t " + tag + "-candidate .",
		"smoke " + tag + "-candidate: " + smokeCommand,
		"podman tag " + tag + "-candidate " + tag,
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("the calls: expected %q, got\n%s", want, calls)
		}
	}
	for _, not := range []string{"podman push", "skopeo copy"} {
		if strings.Contains(calls, not) {
			t.Errorf("the calls: expected no %q, got\n%s", not, calls)
		}
	}
}

func TestLocalFailsOnAFailedSmoke(t *testing.T) {
	f := newFx(t, "que-pasa")
	if r := f.dev([]string{"SMOKE_EXIT=1"}, "local"); r.code != 1 {
		t.Errorf("the exit: expected 1, got %s", r)
	}
}

// --- ref ---

func TestRefPrefersTheCommitsOwnTag(t *testing.T) {
	f := newFx(t, "que-pasa")
	f.inRegistry(image+":"+goldenHash, 1)
	f.inRegistry(image+":main", 2)
	r := f.dev(nil, "ref")
	if want := image + "@" + digest(1) + "\n"; r.code != 0 || r.out != want {
		t.Errorf("expected exit 0 and %q, got %s", want, r)
	}
}

func TestRefFallsBackToMain(t *testing.T) {
	f := newFx(t, "que-pasa")
	f.inRegistry(image+":main", 2)
	r := f.dev(nil, "ref")
	if want := image + "@" + digest(2) + "\n"; r.code != 0 || r.out != want {
		t.Errorf("expected exit 0 and %q, got %s", want, r)
	}
}

func TestRefFailsWhenNeitherExists(t *testing.T) {
	f := newFx(t, "que-pasa")
	r := f.dev(nil, "ref")
	if r.code != 1 {
		t.Errorf("the exit: expected 1, got %s", r)
	}
	for _, want := range []string{"neither", image + ":" + goldenHash, image + ":main"} {
		if !strings.Contains(r.err, want) {
			t.Errorf("stderr: expected it to hold %q, got %q", want, r.err)
		}
	}
	if r.out != "" {
		t.Errorf("stdout: expected nothing, got %q", r.out)
	}
}

// --- usage ---

func TestUsageExits2(t *testing.T) {
	f := newFx(t, "que-pasa")
	rows := []struct {
		name string
		args []string
	}{
		{"no verb", nil},
		{"an unknown verb", []string{"no-such-verb"}},
		{"no sub-verb", []string{"dev-image"}},
		{"an unknown sub-verb", []string{"dev-image", "no-such-command"}},
		{"an unknown flag", []string{"dev-image", "hash", "--no-such-flag"}},
		{"an unknown flag for a path", []string{"images", "--no-such-flag"}},
		{"-C after the sub-verb", []string{"dev-image", "hash", "-C", f.repo}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := f.run(f.repo, nil, row.args...)
			if r.code != 2 {
				t.Errorf("the exit: expected 2, got %s", r)
			}
			if !strings.Contains(r.err, "usage:") || !strings.Contains(r.err, "crate") {
				t.Errorf("stderr: expected it to say how to use crate, got %q", r.err)
			}
			if r.out != "" {
				t.Errorf("stdout: expected nothing, got %q", r.out)
			}
		})
	}
}

// The verbs that do one job of a bare repo take that repo and nothing else. A job with no work passes and says nothing;
// one that cannot run exits 1.
func TestTheVerbsOfABareRepoTakeItAndSayWhetherTheyRan(t *testing.T) {
	// postsubmit has work on any main, and an empty repo has none to run it on, so its case of no work is not here
	for _, name := range []string{"postsubmit", "ship", "cache", "images", "artifacts", "npm"} {
		t.Run(name, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			bare := filepath.Join(f.dir, "bare.git")
			f.git(f.dir, "init", "-q", "--bare", bare)
			for _, args := range [][]string{{name}, {name, bare, "more"}} {
				if r := f.run(f.dir, nil, args...); r.code != 2 || r.err != "crate: usage: crate "+name+" <bare repo>\n" || r.out != "" {
					t.Errorf("%v: expected exit 2 and the usage, got %s", args, r)
				}
			}
			if r := f.run(f.dir, nil, name, f.dir); r.code != 1 || !hasReasonLine(r.err) {
				t.Errorf("a folder that is no bare repo: expected exit 1 and a reason, got %s", r)
			}
			if r := f.run(f.dir, nil, name, bare); name != "postsubmit" && (r.code != 0 || r.out != "" || r.err != "") {
				t.Errorf("no work: expected exit 0 and nothing said, got %s", r)
			}
			must(t, os.RemoveAll(filepath.Join(bare, "crate")))
			must(t, os.WriteFile(filepath.Join(bare, "crate"), nil, 0o644)) // no state folder can be made
			if r := f.run(f.dir, nil, name, bare); r.code != 1 || r.out != "" || r.err != "" {
				t.Errorf("a job that cannot run: expected exit 1 and nothing said, got %s", r)
			}
		})
	}
}

func TestHelpPrintsTheUsageAndExits0(t *testing.T) {
	// A verb that takes a path once took -h or --help for one, and made a folder of that name.
	f := newFx(t, "que-pasa")
	usage := f.run(t.TempDir(), nil, "--help").out
	listed := regexp.MustCompile(`<([a-z-]+(?:\|[a-z-]+)+)>`).FindStringSubmatch(usage)
	if listed == nil {
		t.Fatalf("crate --help: expected the verbs, got %q", usage)
	}
	names := append([]string{""}, strings.Split(listed[1], "|")...)
	for _, name := range names {
		for _, help := range []string{"-h", "-help", "--help"} {
			args := []string{help}
			if name != "" {
				args = []string{name, help}
			}
			t.Run(strings.Join(args, " "), func(t *testing.T) {
				cwd := t.TempDir()
				r := f.run(cwd, nil, args...)
				if r.code != 0 {
					t.Errorf("the exit: expected 0, got %s", r)
				}
				if !strings.HasPrefix(r.out, "usage: crate") || !strings.Contains(r.out, name) {
					t.Errorf("stdout: expected the usage of %q, got %q", name, r.out)
				}
				if r.err != "" {
					t.Errorf("stderr: expected nothing, got %q", r.err)
				}
				if made, _ := os.ReadDir(cwd); len(made) > 0 {
					t.Errorf("the folder: expected nothing made, got %v", made)
				}
			})
		}
	}
}

// --- what the Go verb adds to the template's cases ---

func TestEachVerbPrintsOneLineOnStdout(t *testing.T) {
	// A build's, a pull's and a smoke's output go to stderr: the stand-ins print on stdout, and it must not show.
	rows := []struct {
		name  string
		setup func(f *fx)
		verb  string
		want  string
	}{
		{"hash", func(f *fx) {}, "hash", goldenHash},
		{"ref", func(f *fx) { f.inRegistry(image+":"+goldenHash, 7) }, "ref", goldenRef},
		{"local that builds", func(f *fx) {}, "local", image + ":" + goldenHash},
		{"local that pulls", func(f *fx) { f.inRegistry(image+":"+goldenHash, 7) }, "local", image + ":" + goldenHash},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			row.setup(f)
			r := f.dev(nil, row.verb)
			if r.code != 0 {
				t.Fatalf("the exit: expected 0, got %s", r)
			}
			if got := lines(r.out); len(got) != 1 || !strings.HasSuffix(r.out, "\n") {
				t.Errorf("stdout: expected exactly one line, got %q", r.out)
			}
			if row.want != "" && r.out != row.want+"\n" {
				t.Errorf("stdout: expected %q, got %q", row.want, r.out)
			}
			if row.verb == "local" && row.name == "local that builds" && !strings.Contains(r.err, "STEP 1: building on stdout") {
				t.Errorf("stderr: expected the build's output, got %q", r.err)
			}
		})
	}
}

func TestEveryFailureHasOneReasonLineOnStderr(t *testing.T) {
	rows := []struct {
		name string
		verb string
		env  []string
		prep func(f *fx)
	}{
		{"ref with neither tag", "ref", nil, func(f *fx) {}},
		{"hash with a missing input", "hash", nil, func(f *fx) { f.remove("package-lock.json") }},
		{"local with a failed smoke", "local", []string{"SMOKE_EXIT=1"}, func(f *fx) {}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			row.prep(f)
			r := f.dev(row.env, row.verb)
			if r.code != 1 || !hasReasonLine(r.err) || r.out != "" {
				t.Errorf("expected exit 1, a `crate:` reason line on stderr and nothing on stdout, got %s", r)
			}
		})
	}
}

func TestARegistryThatFailsIsNotAMissingTag(t *testing.T) {
	rows := []struct{ name, skopeo string }{
		{"no answer", "dial tcp 140.82.112.34:443: connect: connection refused"},
		{"a refused login", "unauthorized: authentication required"},
		{"a 5xx", "received unexpected HTTP status: 503 Service Unavailable"},
	}
	for _, row := range rows {
		for _, verb := range []string{"ref"} {
			t.Run(row.name+" "+verb, func(t *testing.T) {
				f := newFx(t, "que-pasa")
				r := f.dev([]string{"SKOPEO_ERR=" + row.skopeo}, verb)
				if r.code != 1 {
					t.Errorf("the exit: expected 1, got %s", r)
				}
				for _, want := range []string{"ghcr.io", goldenHash, row.skopeo} {
					if !strings.Contains(r.err, want) {
						t.Errorf("stderr: expected it to hold %q, got %q", want, r.err)
					}
				}
				if strings.Contains(r.err, "neither") {
					t.Errorf("stderr: a failed registry is not a missing tag, got %q", r.err)
				}
				for _, not := range []string{"podman build", "podman push", "skopeo copy", "smoke "} {
					if strings.Contains(f.calls(), not) {
						t.Errorf("the calls: expected no %q after a failed ask, got\n%s", not, f.calls())
					}
				}
			})
		}
	}
}

func TestDeniedIsAFailureForRefAndNameUnknownIsAMissingTag(t *testing.T) {
	const denied = "denied: requested access to the resource is denied"
	const unknown = "name unknown: repository name not known to registry"
	t.Run("denied ref", func(t *testing.T) {
		f := newFx(t, "que-pasa")
		r := f.dev([]string{"SKOPEO_ERR=" + denied}, "ref")
		if r.code != 1 || !strings.Contains(r.err, denied) || !strings.Contains(r.err, goldenHash) || strings.Contains(r.err, "neither") || r.out != "" {
			t.Errorf("expected exit 1 and a failure that names the tag and skopeo's message, got %s", r)
		}
	})
	t.Run("name unknown ref", func(t *testing.T) {
		f := newFx(t, "que-pasa")
		r := f.dev([]string{"SKOPEO_ERR=" + unknown}, "ref")
		if r.code != 1 || !strings.Contains(r.err, "neither") {
			t.Errorf("expected exit 1 and `neither ... exists`, got %s", r)
		}
	})
}

func TestAStoreThatAnswersNeitherYesNorNoIsAFailure(t *testing.T) {
	f := newFx(t, "que-pasa")
	f.inRegistry(image+":"+goldenHash, 4)
	r := f.dev([]string{"EXISTS_EXIT=125"}, "local")
	if r.code != 1 || !strings.Contains(r.err, "125") || !hasReasonLine(r.err) || r.out != "" {
		t.Errorf("expected exit 1 and a `crate:` line that names the exit 125, got %s", r)
	}
	for _, not := range []string{"podman pull", "podman build"} {
		if strings.Contains(f.calls(), not) {
			t.Errorf("the calls: expected no %q, got\n%s", not, f.calls())
		}
	}
}

func TestALocalPullThatFailsGoesOnToABuild(t *testing.T) {
	f := newFx(t, "que-pasa")
	tag := image + ":" + goldenHash
	f.inRegistry(tag, 4)
	r := f.dev([]string{"FAIL=pull"}, "local")
	if r.code != 0 || r.out != tag+"\n" {
		t.Errorf("expected exit 0 and %q, got %s", tag, r)
	}
	if !strings.Contains(f.calls(), "podman build") {
		t.Errorf("the calls: expected a build after the failed pull, got\n%s", f.calls())
	}
	if !strings.Contains(r.err, "podman pull exploded") {
		t.Errorf("stderr: expected the reason the pull failed, got %q", r.err)
	}
}

func TestAFailedStepExitsWithTheStepAndLeavesNoImage(t *testing.T) {
	tag := image + ":" + goldenHash
	rows := []struct {
		name string
		fail string
		verb string
	}{
		{"build", "build", "local"},
		{"tag", "tag", "local"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			r := f.dev([]string{"FAIL=" + row.fail}, row.verb)
			if r.code != 1 {
				t.Errorf("the exit: expected 1, got %s", r)
			}
			if !strings.Contains(r.err, row.fail) || !strings.Contains(r.err, "podman "+row.fail+" exploded") || !hasReasonLine(r.err) {
				t.Errorf("stderr: expected a `crate:` line that names the step %q, with its output, got %q", row.fail, r.err)
			}
			if r.out != "" {
				t.Errorf("stdout: expected nothing, got %q", r.out)
			}
			store := f.local()
			if strings.Contains(store, tag+"\n") || strings.Contains(store, tag+"-candidate") {
				t.Errorf("this machine: expected neither %s nor its candidate, got %q", tag, store)
			}
		})
	}
}

func TestAGitFailureExitsWithGitsMessage(t *testing.T) {
	f := newFx(t, "que-pasa")
	r := f.dev(nil, "hash", "--rev", "no-such-commit")
	if r.code != 1 || !hasReasonLine(r.err) || !strings.Contains(r.err, "Not a valid object name") {
		t.Errorf("expected exit 1 and a `crate:` line with git's message, got %s", r)
	}
	outside := t.TempDir()
	r = f.run(outside, nil, "dev-image", "hash")
	if r.code != 1 || !hasReasonLine(r.err) || r.out != "" {
		t.Errorf("from a folder that is no checkout: expected exit 1 and a `crate:` line, got %s", r)
	}
}

func TestACallPastItsLimitStopsAndSaysWhatItWaitedFor(t *testing.T) {
	// CRATE_LIMIT_SCALE (a whole number) divides every limit by one factor, so each limit becomes about a second here.
	// A stand-in that never answers must be stopped at its limit: not at once, and not never.
	rows := []struct {
		name  string
		limit float64 // seconds
		hang  string
		verb  string
		want  string
		reg   bool
	}{
		{"skopeo inspect", 30, "skopeo inspect", "ref", "skopeo inspect", false},
		{"podman build", 1800, "build", "local", "podman build", false},
		{"the smoke", 600, "smoke", "local", "smoke", false},
		// a store that is busy is asked again until limit.Busy: that is the time this one waits, and each ask is limit.Podman
		{"podman image exists", 900, "image", "local", "image exists", false},
	}
	timeLike := regexp.MustCompile(`\d+(\.\d+)?\s?(ms|s|m|min)\b`)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			if row.reg {
				f.inRegistry(image+":"+goldenHash, 3)
			}
			scale := int(row.limit)
			r := f.dev([]string{"HANG=" + row.hang, "CRATE_LIMIT_SCALE=" + strconv.Itoa(scale)}, row.verb)
			if r.code != 1 {
				t.Errorf("the exit: expected 1, got %s", r)
			}
			if !strings.Contains(r.err, row.want) || !timeLike.MatchString(r.err) || !hasReasonLine(r.err) {
				t.Errorf("stderr: expected a `crate:` line that names %q and how long it waited, got %q", row.want, r.err)
			}
			if r.took.Seconds() < 0.7 || r.took.Seconds() > 15 {
				t.Errorf("the wait: expected about one second (the limit, scaled), got %v", r.took)
			}
		})
	}
}

// --- the image name ---

func TestAScaleThatIsNotAWholeNumberOfOneOrMoreIsRefusedAndNamed(t *testing.T) {
	for _, bad := range []string{"0", "-3", "1.5", "abc", "0.01"} {
		t.Run(bad, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			f.inRegistry(image+":"+goldenHash, 7)
			r := f.dev([]string{"CRATE_LIMIT_SCALE=" + bad}, "ref")
			if r.code != 1 || !strings.Contains(r.err, "CRATE_LIMIT_SCALE") || !strings.Contains(r.err, bad) || !hasReasonLine(r.err) || r.out != "" {
				t.Errorf("expected exit 1 and a `crate:` line that names CRATE_LIMIT_SCALE and %q, got %s", bad, r)
			}
		})
	}
}

// The image name is [dev] image when the repo names one, else ghcr.io/matta-kelly/<name>-dev from crate.toml's name,
// whatever folder the checkout is in. Each row gives the name through `ref`: the stand-in registry holds the tag
// under the name the row wants, so any other name finds no tag and fails.
func TestTheImageNameIsTheDeclaredOne(t *testing.T) {
	rows := []struct {
		name   string
		folder string // the checkout's folder
		toml   string // the crate.toml, or the fixture's
		cwd    string // "repo", "worktree" (folder x), or "bare" (a clone, que-pasa.git, asked with --rev)
		want   string
	}{
		{"a checkout in a folder of its name", "que-pasa", "", "repo", "ghcr.io/matta-kelly/que-pasa-dev"},
		{"a checkout in another folder", "work", "", "repo", "ghcr.io/matta-kelly/que-pasa-dev"},
		{"a worktree in a folder x", "que-pasa", "", "worktree", "ghcr.io/matta-kelly/que-pasa-dev"},
		{"a bare repo with --rev", "que-pasa", "", "bare", "ghcr.io/matta-kelly/que-pasa-dev"},
		{"[dev] image over name", "work", "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\nimage = \"example.test/team/custom-dev\"\ninputs = [\".crate/pod.yaml\", \".crate/Containerfile\", \"package-lock.json\"]\n", "repo", "example.test/team/custom-dev"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newFx(t, row.folder)
			if row.toml != "" {
				f.commit("crate.toml", row.toml)
			}
			f.inRegistry(row.want+":"+goldenHash, 7)
			cwd := f.repo
			args := []string{"dev-image", "ref"}
			switch row.cwd {
			case "worktree":
				cwd = filepath.Join(f.dir, "x")
				f.git(f.repo, "worktree", "add", "-q", "-b", "wt", cwd)
			case "bare":
				cwd = filepath.Join(f.dir, "que-pasa.git")
				f.git(f.dir, "clone", "-q", "--bare", f.repo, cwd)
				args = append(args, "--rev", f.git(f.repo, "rev-parse", "HEAD"))
			}
			r := f.run(cwd, nil, args...)
			if want := row.want + "@" + digest(7) + "\n"; r.code != 0 || r.out != want {
				t.Errorf("expected exit 0 and %q, got %s", want, r)
			}
		})
	}
}

// A repo declares its name and its inputs: crate guesses neither, and a crate.toml that lacks one is refused with
// the key it lacks. --name is gone: an unknown flag, exit 2.
func TestARepoThatDoesNotDeclareItselfIsRefused(t *testing.T) {
	rows := []struct{ name, toml, says string }{
		{"no crate.toml", "", "needs name"},
		{"no name", "crate = \"5\"\n[dev]\ninputs = [\".crate/pod.yaml\", \".crate/Containerfile\", \"package-lock.json\"]\n", "needs name"},
		{"no [dev]", "crate = \"5\"\nname = \"que-pasa\"\n", "needs [dev] inputs"},
		{"[dev] with no inputs", "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\ncontainerfile = \"docker/Containerfile\"\n", "needs [dev] inputs"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			if row.toml == "" {
				f.remove("crate.toml")
			} else {
				f.commit("crate.toml", row.toml)
			}
			for _, verb := range []string{"hash", "ref", "local"} {
				r := f.dev(nil, verb)
				if r.code != 1 || !strings.Contains(r.err, "crate: ") || !strings.Contains(r.err, row.says) {
					t.Errorf("%s: expected exit 1 and a crate: line that says %q, got %s", verb, row.says, r)
				}
			}
		})
	}
	f := newFx(t, "que-pasa")
	if r := f.dev(nil, "local", "--name", "que-pasa"); r.code != 2 {
		t.Errorf("--name: expected exit 2, an unknown flag, got %s", r)
	}
}

// --- the same tag ---

func TestHashIsTheGoldenTag(t *testing.T) {
	f := newFx(t, "que-pasa")
	if r := f.dev(nil, "hash"); r.code != 0 || r.out != goldenHash+"\n" {
		t.Errorf("expected exit 0 and %q, got %s", goldenHash, r)
	}
}

func TestRefIsTheGoldenRef(t *testing.T) {
	f := newFx(t, "que-pasa")
	f.inRegistry(image+":"+goldenHash, 7)
	if r := f.dev(nil, "ref"); r.code != 0 || r.out != goldenRef+"\n" {
		t.Errorf("expected exit 0 and %q, got %s", goldenRef, r)
	}
}

// --- [dev] ---

func TestDevInputsAreExactlyWhatTheHashCovers(t *testing.T) {
	rows := []struct {
		name   string
		inputs string
		want   string
	}{
		{"the Containerfile and the lock", `[".crate/Containerfile", "package-lock.json"]`, goldenA},
		{"the Containerfile and the README", `[".crate/Containerfile", "README.md"]`, goldenB},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			f.commit("crate.toml", "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\ninputs = "+row.inputs+"\n")
			if r := f.dev(nil, "hash"); r.code != 0 || r.out != row.want+"\n" {
				t.Errorf("expected exit 0 and %q, got %s", row.want, r)
			}
		})
	}
	t.Run("a file the list leaves out", func(t *testing.T) {
		f := newFx(t, "que-pasa")
		f.commit("crate.toml", "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\ninputs = [\".crate/Containerfile\", \"package-lock.json\"]\n")
		f.commit(".crate/pod.yaml", "changed\n")
		if r := f.dev(nil, "hash"); r.out != goldenA+"\n" {
			t.Errorf("the hash: expected %q to stay when an unlisted input changes, got %s", goldenA, r)
		}
	})
}

func TestDevContainerfileMustBeAnInput(t *testing.T) {
	rows := []struct {
		name string
		toml string
		want string
	}{
		{"the default Containerfile", "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\ninputs = [\"package-lock.json\"]\n", ".crate/Containerfile"},
		{"a named Containerfile", "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\ncontainerfile = \"docker/Containerfile\"\ninputs = [\".crate/Containerfile\", \"package-lock.json\"]\n", "docker/Containerfile"},
	}
	for _, row := range rows {
		for _, verb := range []string{"hash", "local"} {
			t.Run(row.name+" "+verb, func(t *testing.T) {
				f := newFx(t, "que-pasa")
				f.commit("docker/Containerfile", "FROM scratch\n")
				f.commit("crate.toml", row.toml)
				r := f.dev(nil, verb)
				if r.code != 1 || !strings.Contains(r.err, row.want) || !hasReasonLine(r.err) || r.out != "" {
					t.Errorf("expected exit 1 and a `crate:` line that names %s, got %s", row.want, r)
				}
				if strings.Contains(f.calls(), "podman build") {
					t.Errorf("the calls: expected no build, got\n%s", f.calls())
				}
			})
		}
	}
}

func TestDevContainerfileIsWhatTheBuildReads(t *testing.T) {
	f := newFx(t, "que-pasa")
	f.commit("docker/Containerfile", "FROM scratch\n")
	f.commit("crate.toml", "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\ncontainerfile = \"docker/Containerfile\"\ninputs = [\"docker/Containerfile\", \"package-lock.json\"]\n")
	r := f.dev(nil, "local")
	if r.code != 0 {
		t.Fatalf("the exit: expected 0, got %s", r)
	}
	if want := "podman build --cgroup-parent=" + f.buildSlice() + " -f docker/Containerfile -t " + strings.TrimSpace(r.out) + "-candidate ."; !strings.Contains(f.calls(), want) {
		t.Errorf("the calls: expected %q, got\n%s", want, f.calls())
	}
}

// smokeCommand is the smoke of the fixture's image: its [tools] setup, in a copy of the commit's tree.
const smokeCommand = "mkdir -p /tmp/smoke && tar -x -C /tmp/smoke && cd /tmp/smoke && npm ci"

// The smoke is [tools] setup, run in the candidate with no network, on the commit's tree given on stdin.
func TestTheSmokeIsSetupWithNoNetworkInTheCandidate(t *testing.T) {
	f := newFx(t, "que-pasa")
	r := f.dev(nil, "local")
	tag := image + ":" + goldenHash
	if r.code != 0 {
		t.Fatalf("the exit: expected 0, got %s", r)
	}
	// confined as the tools member is: the capabilities but three dropped, no new privileges, the tasks and memory limited
	want := regexp.MustCompile(regexp.QuoteMeta("podman run -i --rm --network none --cap-drop=all --cap-add=DAC_OVERRIDE --cap-add=FOWNER --cap-add=SETFCAP "+
		"--security-opt=no-new-privileges --pids-limit=2048 --memory=") + `\d+ --memory-swap=\d+ ` +
		regexp.QuoteMeta("--cgroup-parent="+f.buildSlice()+" "+tag+"-candidate sh -c "+smokeCommand))
	if !want.MatchString(f.calls()) {
		t.Errorf("the calls: expected a match of %q, got\n%s", want, f.calls())
	}
}

// A repo with no [tools] setup has no smoke: the build is tagged as it is.
func TestARepoWithNoSetupHasNoSmoke(t *testing.T) {
	f := newFx(t, "que-pasa")
	f.commit("crate.toml", "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\ninputs = [\".crate/pod.yaml\", \".crate/Containerfile\", \"package-lock.json\"]\n")
	r := f.dev(nil, "local")
	if r.code != 0 || strings.TrimSpace(r.out) != image+":"+goldenHash {
		t.Fatalf("expected exit 0 and the tag, got %s", r)
	}
	if got := f.callsMatching("podman run", "smoke "); got != "" {
		t.Errorf("the calls: expected no smoke, got\n%s", got)
	}
}

// --- the folder and the flags ---

func TestDashCActsOnItsPathFromAnyFolder(t *testing.T) {
	// One row per verb that takes a checkout. Each later cl adds its verbs here.
	rows := []struct {
		name string
		args []string
		reg  bool
	}{
		{"dev-image hash", []string{"dev-image", "hash"}, false},
		{"dev-image ref", []string{"dev-image", "ref"}, true},
		{"dev-image local", []string{"dev-image", "local"}, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			if row.reg {
				f.inRegistry(image+":"+goldenHash, 7)
			}
			f.commit("sub/deeper/file.txt", "x\n")
			other := t.TempDir()
			inside := f.run(f.repo, nil, row.args...)
			below := f.run(filepath.Join(f.repo, "sub", "deeper"), nil, row.args...)
			away := f.run(other, nil, append([]string{"-C", f.repo}, row.args...)...)
			rel := f.run(f.dir, nil, append([]string{"-C", "que-pasa"}, row.args...)...)
			if inside.code != 0 || inside.out == "" {
				t.Fatalf("from inside the checkout: expected exit 0 and a result, got %s", inside)
			}
			for name, got := range map[string]result{"from a folder below its root": below, "with -C from another folder": away, "with a relative -C": rel} {
				if got.code != inside.code || got.out != inside.out {
					t.Errorf("%s: expected %s\ngot %s", name, inside, got)
				}
			}
		})
	}
}

// --- a commit with no checkout ---

func TestRevReadsTheCommitsTreeFromABareRepo(t *testing.T) {
	f := newFx(t, "que-pasa")
	f.commit("crate.toml", "crate = \"5\"\nname = \"que-pasa\"\n\n[dev]\ninputs = [\".crate/Containerfile\", \"package-lock.json\"]\n")
	first := f.git(f.repo, "rev-parse", "HEAD")
	// the head moves on: a new name and other inputs, and a changed lock
	f.commit("crate.toml", "crate = \"5\"\nname = \"other\"\n\n[dev]\ninputs = [\".crate/Containerfile\", \"README.md\"]\n")
	f.commit("package-lock.json", "a newer lock\n")
	bare := filepath.Join(f.dir, "somewhere.git")
	f.git(f.dir, "clone", "-q", "--bare", f.repo, bare)
	checkout := filepath.Join(f.dir, "at-first")
	f.git(f.repo, "worktree", "add", "-q", "--detach", checkout, first)
	f.inRegistry("ghcr.io/matta-kelly/que-pasa-dev:"+goldenA, 7)

	hashBare := f.run(bare, nil, "dev-image", "hash", "--rev", first)
	hashCheckout := f.run(checkout, nil, "dev-image", "hash")
	refBare := f.run(bare, nil, "dev-image", "ref", "--rev", first)
	refCheckout := f.run(checkout, nil, "dev-image", "ref")
	if hashBare.code != 0 || hashBare.out != goldenA+"\n" || hashBare.out != hashCheckout.out {
		t.Errorf("hash --rev from a bare repo: expected %q as in a checkout of the commit (%s), got %s", goldenA, hashCheckout, hashBare)
	}
	if want := "ghcr.io/matta-kelly/que-pasa-dev@" + digest(7) + "\n"; refBare.code != 0 || refBare.out != want || refBare.out != refCheckout.out {
		t.Errorf("ref --rev from a bare repo: expected %q as in a checkout of the commit (%s), got %s", want, refCheckout, refBare)
	}
	if head := f.run(f.repo, nil, "dev-image", "hash", "--rev", "HEAD"); head.out == hashBare.out {
		t.Errorf("--rev HEAD in the checkout: expected the head's own hash, not the first commit's %q", hashBare.out)
	}
}

func TestRevIsRefusedByVerbsThatBuildFromACheckout(t *testing.T) {
	for _, verb := range []string{"local"} {
		t.Run(verb, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			r := f.dev(nil, verb, "--rev", "HEAD")
			if r.code != 2 || !strings.Contains(r.err, "checkout") {
				t.Errorf("expected exit 2 and a message that %s builds from a checkout, got %s", verb, r)
			}
			if strings.Contains(f.calls(), "podman") || strings.Contains(f.calls(), "skopeo") {
				t.Errorf("the calls: expected none, got\n%s", f.calls())
			}
		})
	}
}

// --- a remote engine ---

func TestARemoteEngineNeedsOnlyPodmanAndSkopeoOnThePath(t *testing.T) {
	f := newFx(t, "que-pasa")
	env := []string{"CONTAINER_HOST=unix:///run/podman/podman.sock", "REMOTE_GUARD=1", f.stubPATH()}
	tag := image + ":" + goldenHash
	f.inRegistry(image+":main", 2)
	hash := f.dev(env, "hash")
	ref := f.dev(env, "ref")
	local := f.dev(env, "local")
	for name, r := range map[string]result{"hash": hash, "ref": ref, "local": local} {
		if r.code != 0 {
			t.Errorf("%s with CONTAINER_HOST and no machine file: expected exit 0, got %s", name, r)
		}
	}
	if local.out != tag+"\n" {
		t.Errorf("local: expected %q, got %q", tag, local.out)
	}
	calls := f.calls()
	if strings.Contains(calls, "--cgroup-parent") || strings.Contains(calls, "FORBIDDEN") {
		t.Errorf("the calls: expected no cgroup, systemd-run or user manager, got\n%s", calls)
	}
	allowed := regexp.MustCompile(`^(podman (image (exists|rm) |images |pull |build |tag |push |run )|skopeo (inspect|copy) |smoke )`)
	for _, l := range lines(calls) {
		if !allowed.MatchString(l) {
			t.Errorf("a call outside podman image exists, images, pull, build, tag, image rm and push, and skopeo: %q", l)
		}
	}
	if !strings.Contains(calls, "podman build") {
		t.Errorf("the calls: expected a build, got\n%s", calls)
	}
}

// --- the machine seam ---

// A machine with no file still places the build under crate's slice, and says nothing of it: an untuned machine is
// bounded too.
func TestAMachineWithNoFilePlacesTheBuildUnderCratesSlice(t *testing.T) {
	f := newFx(t, "que-pasa")
	r := f.dev(nil, "local")
	if r.code != 0 || strings.Contains(r.err, "places nothing") {
		t.Errorf("local that builds with no machine file: expected exit 0 and no word that it places nothing, got %s", r)
	}
	if want := "--cgroup-parent=" + f.buildSlice(); !strings.Contains(f.calls(), want) {
		t.Errorf("the build: expected it placed with %q, got\n%s", want, f.calls())
	}
}

func TestAMachineWithAFilePlacesTheBuildUnderItsSlice(t *testing.T) {
	f := newFx(t, "que-pasa")
	slice := testSliceName()
	stopUserSlices(t, slice)
	file := filepath.Join(f.dir, "machine.toml")
	must(t, os.WriteFile(file, []byte("[count]\ncheck = 2\npostsubmit = 1\nattempt = 4\n"), 0o644))
	r := f.dev([]string{"CRATE_MACHINE=" + file, "CRATE_SLICE=" + slice}, "local")
	if r.code != 0 {
		t.Errorf("local that builds, with a machine file: expected exit 0, got %s", r)
	}
	if want := "--cgroup-parent=" + slice; !strings.Contains(f.calls(), want) {
		t.Errorf("the build: expected it placed with %q, got\n%s", want, f.calls())
	}
}
