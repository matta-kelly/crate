package main_test

// The tests of `crate dev-image` and of crate's usage, by the built binary. How a dev image is pulled, built and smoked:
// internal/devimage.

import (
	"os"
	"path/filepath"
	"regexp"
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
	if r.code != 1 || !hasReasonLine(r.err) {
		t.Errorf("expected exit 1 and a `crate:` line, got %s", r)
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

// A registry that says a tag is not there gives the next one. Any other failure of the ask is said, with the registry's
// words, and is never read as a missing tag.
func TestARegistryThatFailsIsNotAMissingTag(t *testing.T) {
	for _, said := range []string{"dial tcp 140.82.112.34:443: connect: connection refused", "unauthorized: authentication required",
		"received unexpected HTTP status: 503 Service Unavailable", "denied: requested access to the resource is denied"} {
		f := newFx(t, "que-pasa")
		r := f.dev([]string{"SKOPEO_ERR=" + said}, "ref")
		if r.code != 1 || !hasReasonLine(r.err) || !strings.Contains(r.err, image+":"+goldenHash) || !strings.Contains(r.err, said) || strings.Contains(r.err, "neither") || r.out != "" {
			t.Errorf("%s: expected exit 1 and a reason that names the tag and the registry's words, got %s", said, r)
		}
	}
	f := newFx(t, "que-pasa")
	if r := f.dev([]string{"SKOPEO_ERR=name unknown: repository name not known to registry"}, "ref"); r.code != 1 || !strings.Contains(r.err, "neither") {
		t.Errorf("name unknown: expected exit 1 and `neither ... exists`, got %s", r)
	}
}

// CRATE_LIMIT_SCALE divides every limit, so the ask's is about a second here: a registry that never answers is stopped
// then, and named.
func TestARegistryThatNeverAnswersIsStoppedAtTheLimit(t *testing.T) {
	f := newFx(t, "que-pasa")
	r := f.dev([]string{"HANG=skopeo inspect", "CRATE_LIMIT_SCALE=30"}, "ref")
	if r.code != 1 || !hasReasonLine(r.err) || !regexp.MustCompile(`skopeo inspect.*\d+m?s`).MatchString(r.err) {
		t.Errorf("expected exit 1 and a reason that names skopeo inspect and how long it waited, got %s", r)
	}
	if r.took.Seconds() < 0.7 || r.took.Seconds() > 15 {
		t.Errorf("the wait: expected about a second, got %v", r.took)
	}
}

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
// the key it lacks.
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
			for _, verb := range []string{"hash", "ref"} {
				r := f.dev(nil, verb)
				if r.code != 1 || !strings.Contains(r.err, "crate: ") || !strings.Contains(r.err, row.says) {
					t.Errorf("%s: expected exit 1 and a crate: line that says %q, got %s", verb, row.says, r)
				}
			}
		})
	}
}

func TestHashIsTheGoldenTag(t *testing.T) {
	f := newFx(t, "que-pasa")
	if r := f.dev(nil, "hash"); r.code != 0 || r.out != goldenHash+"\n" {
		t.Errorf("expected exit 0 and %q, got %s", goldenHash, r)
	}
}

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
		t.Run(row.name, func(t *testing.T) {
			f := newFx(t, "que-pasa")
			f.commit("docker/Containerfile", "FROM scratch\n")
			f.commit("crate.toml", row.toml)
			r := f.dev(nil, "hash")
			if r.code != 1 || !strings.Contains(r.err, row.want) || !hasReasonLine(r.err) || r.out != "" {
				t.Errorf("expected exit 1 and a `crate:` line that names %s, got %s", row.want, r)
			}
		})
	}
}

func TestDashCActsOnItsPathFromAnyFolder(t *testing.T) {
	f := newFx(t, "que-pasa")
	f.commit("sub/deeper/file.txt", "x\n")
	for name, got := range map[string]result{
		"from a folder below its root": f.run(filepath.Join(f.repo, "sub", "deeper"), nil, "dev-image", "hash"),
		"with -C from another folder":  f.run(t.TempDir(), nil, "-C", f.repo, "dev-image", "hash"),
		"with a relative -C":           f.run(f.dir, nil, "-C", "que-pasa", "dev-image", "hash"),
	} {
		if got.code != 0 || got.out != goldenHash+"\n" {
			t.Errorf("%s: expected exit 0 and %q, got %s", name, goldenHash, got)
		}
	}
}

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
