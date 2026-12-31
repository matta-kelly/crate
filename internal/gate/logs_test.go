package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/logs"
	"github.com/matta-kelly/crate/internal/logs/logstest"
	"github.com/matta-kelly/crate/internal/record"
)

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode() & (os.ModePerm | os.ModeSetgid)
}

// A change's log is made 0640 in its repo's folder under the logs' root, not in the bare repo; FixLogs takes a log made
// before, with another mode, to the same: crate apply runs it, so nothing is set by hand.
func TestAChangesLogIsInTheLogsFolderAndFixLogsMendsThe(t *testing.T) {
	logstest.Root(t)
	f := newFixture(t, "")
	sha := f.change("a change", map[string]string{"x": "1"})
	want := filepath.Join(logs.Dir(f.repo.Name()), "land-"+sha+".log")
	if got := f.repo.entryLog(sha); got != want {
		t.Fatalf("a change's log: expected %s, got %s", want, got)
	}
	if got := modeOf(t, want); got != logs.FileMode {
		t.Errorf("a change's log: expected %v, got %v", logs.FileMode, got)
	}
	if _, err := os.Stat(f.repo.state("queue", sha+".log")); err == nil {
		t.Error("expected no log in the bare repo's own folder")
	}
	old := filepath.Join(f.repo.outputDir(), "check-0000.log")
	if err := os.WriteFile(old, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(want, 0o644)
	if err := f.repo.FixLogs(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{old, want} {
		if got := modeOf(t, p); got != logs.FileMode {
			t.Errorf("%s: expected FixLogs to take it to %v, got %v", p, logs.FileMode, got)
		}
	}
	if got := modeOf(t, f.repo.outputDir()); got != logs.DirMode {
		t.Errorf("the repo's folder: expected %v, got %v", logs.DirMode, got)
	}
}

// A change that entered before the logs had a root keeps its log where it began.
func TestAChangeThatEnteredBeforeKeepsItsLogWhereItBegan(t *testing.T) {
	f := newFixture(t, "")
	sha := strings.Repeat("c", 40)
	if err := os.MkdirAll(f.repo.state("queue"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := f.repo.state("queue", sha+".log")
	if err := os.WriteFile(old, []byte("begun\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := f.repo.entryLog(sha); got != old {
		t.Errorf("expected the log where it began, %s, got %s", old, got)
	}
}

// A machine without the logs' root: the door refuses a change (the pusher is told which folder and whose declaration),
// a check records an error and not a fail, and crate makes no folder of its own for the logs: not the root, and not one
// in the bare repo's home.
func TestAMachineWithoutTheLogsRootTakesNoChangeAndErrsACheck(t *testing.T) {
	f := newFixture(t, "")
	missing := filepath.Join(t.TempDir(), "var-log-crate")
	t.Setenv(logs.RootEnv, missing)

	f.git(f.client, "checkout", "-q", "--detach", "main")
	f.write("y", "2")
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", "a change")
	sha := f.git(f.client, "rev-parse", "HEAD")
	f.git(f.client, "push", "-q", f.repo.Bare, "HEAD:refs/heads/a-change")
	refused := f.repo.Admit([]Update{{Old: strings.Repeat("0", 40), New: sha, Ref: queueRef(sha)}})
	if len(refused) != 1 || !strings.Contains(refused[0], missing) || !strings.Contains(refused[0], "dazoo declares it") {
		t.Errorf("the door: expected the push refused, with %s and dazoo's declaration, got %q", missing, refused)
	}
	if _, err := f.repo.enter(sha, ""); err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "dazoo declares it") {
		t.Errorf("enter: expected an error that names %s and dazoo's declaration, got %v", missing, err)
	}

	rn := &run{slot: 0, changes: []Entry{{Sha: sha}}, base: f.repo.main(), tip: sha}
	err := f.repo.checkRun(context.Background(), rn)
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("checkRun: expected the error that names %s, got %v", missing, err)
	}
	data, rerr := os.ReadFile(f.repo.state("log.jsonl"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	last := string(data)[strings.LastIndex(strings.TrimSpace(string(data)), "\n")+1:]
	for _, want := range []string{`"verdict":"` + record.Error + `"`, `"failed_check":"logs"`, "dazoo declares it"} {
		if !strings.Contains(last, want) {
			t.Errorf("expected the check's total to say %s, got %s", want, last)
		}
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("expected crate not to make the root")
	}
}

// Every layer's output file, and a change's log, is made in its repo's folder and has the folder's group, which is not
// the process's primary group: made in place, it inherits the group from the setgid folder, and nothing is moved into
// the folder or changed by chgrp (crate's workers may not: they are not yet in the group).
func TestEveryLayersOutputFileHasTheFoldersGroup(t *testing.T) {
	_, gid := logstest.Root(t)
	f := newFixture(t, "")
	sha := f.change("a change", map[string]string{"x": "1"})
	files := map[string]string{"land": f.repo.entryLog(sha)}
	for _, layer := range []string{record.LayerCheck, record.LayerRelease, record.LayerArtifact,
		record.LayerImage, record.LayerMirror, record.LayerIntake, record.LayerCache, record.LayerStatus} {
		rec := f.repo.begin(layer, "", sha, nil)
		rec.End(record.Error, record.Detail{FailedCheck: "x", Reason: "a reason"}) // a failed run's file is made with its reason
		made, _ := filepath.Glob(filepath.Join(logs.Dir(f.repo.Name()), layer+"-*.log"))
		if len(made) != 1 {
			t.Fatalf("%s: expected one file of its run, got %v", layer, made)
		}
		files[layer] = made[0]
	}
	for layer, path := range files {
		if filepath.Dir(path) != logs.Dir(f.repo.Name()) {
			t.Errorf("%s: expected the file in %s, got %s", layer, logs.Dir(f.repo.Name()), path)
		}
		if g := logstest.GroupOf(t, path); g != gid {
			t.Errorf("%s: expected the folder's group %d, not the process's %d, got %d (%s)", layer, gid, os.Getgid(), g, path)
		}
		if got := modeOf(t, path); got != logs.FileMode {
			t.Errorf("%s: expected %v, got %v", layer, logs.FileMode, got)
		}
	}
}

// A repo's folder of logs that takes no file refuses a push at the door too, and the door leaves nothing in one that does.
func TestTheDoorRefusesAChangeWhoseLogCannotBeMade(t *testing.T) {
	f := newFixture(t, "")
	f.git(f.client, "checkout", "-q", "--detach", "main")
	f.write("y", "2")
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", "a change")
	sha := f.git(f.client, "rev-parse", "HEAD")
	f.git(f.client, "push", "-q", f.repo.Bare, "HEAD:refs/heads/a-change")
	push := []Update{{Old: strings.Repeat("0", 40), New: sha, Ref: queueRef(sha)}}

	root := t.TempDir()
	t.Setenv(logs.RootEnv, root)
	if refused := f.repo.Admit(push); len(refused) != 0 {
		t.Errorf("a folder that takes a log: expected the push admitted, got %q", refused)
	}
	if left, _ := os.ReadDir(f.repo.outputDir()); len(left) != 0 {
		t.Errorf("the door: expected nothing left in the logs' folder, got %v", left)
	}
	if err := os.RemoveAll(f.repo.outputDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.repo.outputDir(), nil, 0o644); err != nil { // a file where the repo's folder goes
		t.Fatal(err)
	}
	if refused := f.repo.Admit(push); len(refused) != 1 || !strings.Contains(refused[0], f.repo.outputDir()) {
		t.Errorf("expected the push refused, with the folder named, got %q", refused)
	}
}
