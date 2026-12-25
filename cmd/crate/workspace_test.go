package main_test

// The workspace verbs, through the built crate: what each passes on and says, from inside the folder and with -C.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A name that is not a DNS label is refused with the reason, before podman is called: the declared one, and, with none
// declared, the repo's own folder, which a worktree's name begins with.
func TestANameThatIsNoDNSLabelIsRefused(t *testing.T) {
	f := newFx(t, "Bad_Repo")
	side := filepath.Join(f.dir, "side")
	f.commit("crate.toml", "crate = \"5\"\n")
	f.git(f.repo, "worktree", "add", "-q", side)
	f.commit("crate.toml", "crate = \"5\"\nname = \"Bad_Name\"\n")
	for _, args := range [][]string{{"up"}, {"up", "--attempt"}} {
		for dir, name := range map[string]string{f.repo: "Bad_Name-bad-repo", side: "Bad_Repo-side"} {
			r := f.run(dir, nil, args...)
			if r.code != 1 || !strings.Contains(r.err, name) || !strings.Contains(r.err, "DNS label") {
				t.Errorf("crate %v: expected exit 1 and a reason that names %s and DNS label, got %s", args, name, r)
			}
		}
	}
	if calls := f.calls(); strings.Contains(calls, "podman") {
		t.Errorf("expected no podman call before the refusal, got\n%s", calls)
	}
}

// crate run passes every word as argv, its flags among them, runs in the caller's folder inside the checkout and the
// checkout's root outside it, gives the command's exit and its stdin, keeps its stderr apart, and makes the workspace first.
func TestRunRunsTheCommandAsItIsGiven(t *testing.T) {
	t.Parallel()
	w := newOne(t, map[string]string{"src/README.md": "readme\n"})
	src := filepath.Join(w.root, "src")
	for _, row := range []struct {
		dir  string
		args []string
		want string
	}{
		{w.root, []string{"run", "sh", "-c", `echo "$1"`, "x", "-h"}, "-h"}, // no up before it
		{w.root, []string{"run", "--", "sh", "-c", `echo "$1"`, "x", "--help"}, "--help"},
		{w.root, []string{"run", "pwd"}, w.root},
		{src, []string{"run", "pwd"}, src},
		{w.dir, []string{"-C", w.root, "run", "pwd"}, w.root},
	} {
		if got := w.ok(row.dir, row.args...); got != row.want {
			t.Errorf("crate %v in %s: expected %q, got %q", row.args, row.dir, row.want, got)
		}
	}
	if r := w.crate(w.dir, "-C", w.root, "run", "sh", "-c", "exit 7"); r.code != 7 {
		t.Errorf("run's exit: expected 7, got %s", r)
	}

	// a program drives the tools member: it writes a file from stdin, and reads a listing from stdout
	cmd := w.command(w.dir, "-C", w.root, "run", "sh", "-c", "cat > from-stdin; echo out; echo err >&2")
	cmd.Stdin = strings.NewReader("given on stdin\n")
	var errb strings.Builder
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("crate run: %v: %s", err, errb.String())
	}
	if got, err := os.ReadFile(filepath.Join(w.root, "from-stdin")); err != nil || string(got) != "given on stdin\n" {
		t.Errorf("run's stdin: expected the file to hold what was given, got %q, %v", got, err)
	}
	if string(out) != "out\n" || !strings.Contains(errb.String(), "err") {
		t.Errorf("run: expected out on stdout alone and err on stderr, got %q and %q", out, errb.String())
	}
}

// run -e NAME gives the tools member the host's NAME, its value never in argv.
func TestRunPassesTheHostsEnvByName(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	w.env = []string{"CRATE_TEST_SECRET=s3cret value", "CRATE_TEST_OTHER=two"}
	if got := w.ok(w.root, "run", "-e", "CRATE_TEST_SECRET", "-e", "CRATE_TEST_OTHER", "--", "sh", "-c", `echo "$CRATE_TEST_SECRET|$CRATE_TEST_OTHER"`); got != "s3cret value|two" {
		t.Errorf("run -e: expected the host's values, got %q", got)
	}
}

// -e refuses a NAME the host has not set, named, and a word that is not a name, and makes and runs nothing.
func TestANameThatCannotBePassedIsRefused(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	for verb, then := range map[string][]string{"up": nil, "run": {"touch", "ran"}} {
		w.refused("CRATE_TEST_UNSET is not set", w.root, append([]string{verb, "-e", "CRATE_TEST_UNSET"}, then...)...)
		if r := w.crate(w.root, append([]string{verb, "-e", "NOT-A-NAME"}, then...)...); r.code != 2 {
			t.Errorf("%s -e of a word that is not a name: expected the usage, exit 2, got %s", verb, r)
		}
	}
	if left := w.kept(); len(left) > 0 || w.crateFile("clone", "ran") != "" {
		t.Errorf("refused: expected nothing made and nothing run, got %q", left)
	}
}

// up is a run on the person's record: a JSON line per step it took and a total, and its summary on stderr. A second up
// finds the tools member made, so it takes no setup.
func TestUpRecordsItsRun(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	for range 2 {
		if r := w.crate(w.root, "up"); r.code != 0 || !strings.Contains(r.err, "crate: hold ") || !strings.Contains(r.err, "; total ") {
			t.Errorf("up: expected its summary on stderr, got %s", r)
		}
	}
	data, err := os.ReadFile(w.at("state/crate/log.jsonl"))
	if err != nil {
		t.Fatalf("the record: %v", err)
	}
	var runs []string
	last := ""
	for _, l := range lines(string(data)) {
		var line struct{ Run, Layer, Source, Repo, System, Commit, Step, Verdict string }
		if err := json.Unmarshal([]byte(l), &line); err != nil {
			t.Fatalf("not a JSON line: %q", l)
		}
		if line.Layer != "work" || line.Source != "crate" || line.System != w.name+"-clone" || line.Repo == "" || len(line.Commit) != 40 {
			t.Errorf("a line lost the run's fields: %q", l)
		}
		if line.Run != last {
			runs, last = append(runs, ""), line.Run
		}
		runs[len(runs)-1] += line.Step + ":" + line.Verdict + " "
	}
	want := []string{"hold:pass image:pass services:pass tools:pass setup:pass total:pass ", "hold:pass image:pass services:pass tools:pass total:pass "}
	if strings.Join(runs, "\n") != strings.Join(want, "\n") {
		t.Errorf("two ups: expected\n%q, got\n%q", want, runs)
	}
}

// up, services, logs and down each act on the folder of -C. services makes the pods again and leaves the tools member as it
// is, and a member that was stopped starts again.
func TestTheWorkspaceVerbsAndDashC(t *testing.T) {
	t.Parallel()
	w := newOne(t, map[string]string{"pod.yaml": strings.Replace(born, `"-c", "`, `"-c", "echo service-up; `, 1)})
	away, name := t.TempDir(), w.name+"-clone"
	is := func(kind, member, what string) string {
		t.Helper()
		return w.in(w.dir, "podman", kind, "inspect", name+member, "--format", what)
	}
	w.ok(away, "-C", w.root, "up")
	w.word(w.root)
	if said := w.ok(away, "-C", w.root, "logs", "postgres"); !strings.Contains(said, "service-up") {
		t.Errorf("logs postgres with -C: expected service-up, got %q", said)
	}

	pod, tools := is("pod", "-postgres", "{{.Id}}"), is("container", "-tools", "{{.Id}} {{.State.StartedAt}}")
	w.ok(away, "-C", w.root, "services")
	if is("pod", "-postgres", "{{.Id}}") == pod {
		t.Errorf("services: expected a new pod, still %s", pod)
	}
	if got := is("container", "-tools", "{{.Id}} {{.State.StartedAt}}"); got != tools {
		t.Errorf("services: expected the tools member %q to stay, got %q", tools, got)
	}

	w.in(w.dir, "podman", "stop", "-t", "0", name+"-tools")
	w.ok(away, "-C", w.root, "up")
	if got := is("container", "-tools", "{{.Id}} {{.State.Running}}"); got != strings.Fields(tools)[0]+" true" {
		t.Errorf("a stopped member: expected %s running again, got %q", tools, got)
	}

	w.ok(away, "-C", w.root, "down")
	if left := w.all(); len(left) > 0 {
		t.Errorf("after down: expected nothing, got %v", left)
	}
	if r := w.crate(away, "-C", w.root, "down"); r.code != 0 || r.err != "" {
		t.Errorf("a second down: expected exit 0 and no word, got %s", r)
	}
}
