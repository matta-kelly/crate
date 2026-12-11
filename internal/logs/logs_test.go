package logs_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/logs"
	"github.com/matta-kelly/crate/internal/logs/logstest"
)

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode() & (os.ModePerm | os.ModeSetgid)
}

// A repo's folder is made 2750 and a log 0640 under the root, whatever the umask, both with the root's group, which is
// not the process's primary group: made in place, they inherit it, and crate never changes a group.
func TestARepoFolderAndALogAreMadeWithTheRootsGroup(t *testing.T) {
	root, gid := logstest.Root(t)
	syscall.Umask(0) // the widest umask: the modes are crate's, not the umask's
	if err := logs.Ready("dazoo"); err != nil {
		t.Fatal(err)
	}
	f, err := logs.Open(filepath.Join(logs.Dir("dazoo"), "check-1.log"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if got := mode(t, logs.Dir("dazoo")); got != logs.DirMode {
		t.Errorf("the repo's folder: expected %v, got %v", logs.DirMode, got)
	}
	for _, p := range []string{logs.Dir("dazoo"), filepath.Join(logs.Dir("dazoo"), "check-1.log")} {
		if g := logstest.GroupOf(t, p); g != gid {
			t.Errorf("%s: expected the root's group %d, not the process's %d, got %d", p, gid, os.Getgid(), g)
		}
	}
	if got := mode(t, filepath.Join(logs.Dir("dazoo"), "check-1.log")); got != logs.FileMode {
		t.Errorf("the log: expected %v, got %v", logs.FileMode, got)
	}
	if got := mode(t, root); got != logs.DirMode {
		t.Errorf("the root is dazoo's: expected it untouched (%v), got %v", logs.DirMode, got)
	}
}

// A mend of a folder never takes setgid off: chmod(2) does that when the caller is not in the folder's group, as a
// worker is not, so a folder that has setgid keeps it, and one that has not is not given it by a chmod.
func TestAMendOfAFolderKeepsItsSetgidAndNeverAsksForIt(t *testing.T) {
	logstest.Root(t)
	if err := logs.Ready("a"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(logs.Dir("a"), logs.DirMode|0o005); err != nil { // too wide, with setgid
		t.Fatal(err)
	}
	if err := logs.Ready("a"); err != nil {
		t.Fatal(err)
	}
	if got := mode(t, logs.Dir("a")); got != logs.DirMode {
		t.Errorf("expected 2750 kept, got %v", got)
	}
}

// A log with another group (made when the folder was not setgid) is replaced by a copy made in place, with the folder's
// group, the same bytes and the same time; a log still being written (touched this minute) is left for the next time.
func TestFixGivesALogTheFoldersGroupByACopyMadeInPlace(t *testing.T) {
	_, gid := logstest.Root(t)
	if err := logs.Ready("a"); err != nil {
		t.Fatal(err)
	}
	dir := logs.Dir("a")
	old, fresh := filepath.Join(dir, "check-old.log"), filepath.Join(dir, "check-fresh.log")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("what the check said\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(p, -1, os.Getgid()); err != nil { // the group of a file made outside the folder
			t.Fatal(err)
		}
	}
	then := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, then, then); err != nil {
		t.Fatal(err)
	}
	if err := logs.Fix(dir, ".log"); err != nil {
		t.Fatal(err)
	}
	if g := logstest.GroupOf(t, old); g != gid {
		t.Errorf("the old log: expected the folder's group %d, got %d", gid, g)
	}
	if data, _ := os.ReadFile(old); string(data) != "what the check said\n" {
		t.Errorf("the old log: expected the same bytes, got %q", data)
	}
	if info, _ := os.Stat(old); !info.ModTime().Equal(then.Truncate(0)) && info.ModTime().Sub(then) > time.Second {
		t.Errorf("the old log: expected its time kept, got %v", info.ModTime())
	}
	if got := mode(t, old); got != logs.FileMode {
		t.Errorf("the old log: expected %v, got %v", logs.FileMode, got)
	}
	if g := logstest.GroupOf(t, fresh); g == gid {
		t.Errorf("a log touched this minute: expected it left for the next time, but it has the folder's group")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("expected no temporary file left, got %v", entries)
	}
}

// A machine with no root has no logs: Ready says which folder is missing and that dazoo declares it, Open fails, and both make
// nothing, not the root and not a folder beside it, never one in the account's home.
func TestAMachineWithoutTheRootHasNoLogsAndSaysWhy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(t.TempDir(), "var-log-crate")
	t.Setenv(logs.RootEnv, root)
	if err := logs.Ready("dazoo"); err == nil || !strings.Contains(err.Error(), root) || !strings.Contains(err.Error(), "dazoo declares it") {
		t.Errorf("Ready: expected an error that names %s and dazoo's declaration, got %v", root, err)
	}
	if f, err := logs.Open(filepath.Join(logs.Dir("dazoo"), "check-1.log")); err == nil {
		f.Close()
		t.Error("Open: expected an error: its folder's parent, the root, is not there")
	}
	if _, err := os.Stat(root); err == nil {
		t.Error("expected the root not made")
	}
	if entries, _ := os.ReadDir(home); len(entries) > 0 {
		t.Errorf("expected nothing made in the account's home, got %v", entries)
	}
}

// Fix takes a repo's folder and its logs made before, with other modes, to the logs', and leaves other files.
func TestFixTakesAFolderAndItsLogsToTheLogsModes(t *testing.T) {
	dir := t.TempDir()
	log, other := filepath.Join(dir, "a.log"), filepath.Join(dir, "x.json")
	for _, p := range []string{log, other} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := logs.Fix(dir, ".log"); err != nil {
		t.Fatal(err)
	}
	if got := mode(t, dir); got != logs.DirMode { // this process is in the folder's group, so it may give setgid
		t.Errorf("the folder: expected %v, got %v", logs.DirMode, got)
	}
	if got := mode(t, log); got != logs.FileMode {
		t.Errorf("the log: expected %v, got %v", logs.FileMode, got)
	}
	if got := mode(t, other); got != 0o644 {
		t.Errorf("a file that is no log: expected it left at 0644, got %v", got)
	}
	if err := logs.Fix(filepath.Join(dir, "none"), ".log"); err != nil {
		t.Errorf("a folder that is not there is nothing to mend, got %v", err)
	}
}

// The mode of a folder: setgid where the caller may set it or the folder has it, never asked for by a caller outside the
// group, since chmod(2) would take it off instead.
func TestAFoldersModeKeepsSetgidAndAsksForItOnlyOfAMember(t *testing.T) {
	rows := []struct {
		name    string
		current os.FileMode
		member  bool
		want    os.FileMode
	}{
		{"a member mends a folder that lost setgid", 0o750, true, logs.DirMode},
		{"a member keeps it", logs.DirMode, true, logs.DirMode},
		{"a caller outside the group keeps a folder's setgid", logs.DirMode | 0o005, false, logs.DirMode},
		{"a caller outside the group does not ask for it", 0o755, false, 0o750},
	}
	for _, row := range rows {
		if got := logs.DirModeFor(row.current, row.member); got != row.want {
			t.Errorf("%s: expected %v, got %v", row.name, row.want, got)
		}
	}
}

// A member of the folder's group, as crate apply is, puts setgid back on a folder that lost it, and then a log with
// another group is mended into the folder's.
func TestAMemberPutsSetgidBackAndFixMendsTheLogsAfterIt(t *testing.T) {
	_, gid := logstest.Root(t)
	if err := logs.Ready("a"); err != nil {
		t.Fatal(err)
	}
	dir := logs.Dir("a")
	if err := os.Chmod(dir, 0o750); err != nil { // setgid lost, as a worker's chmod loses it
		t.Fatal(err)
	}
	log := filepath.Join(dir, "check-1.log")
	if err := os.WriteFile(log, []byte("x\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(log, -1, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	then := time.Now().Add(-time.Hour)
	if err := os.Chtimes(log, then, then); err != nil {
		t.Fatal(err)
	}
	if err := logs.Fix(dir, ".log"); err != nil {
		t.Fatal(err)
	}
	if got := mode(t, dir); got != logs.DirMode {
		t.Errorf("the folder: expected setgid put back (%v), got %v", logs.DirMode, got)
	}
	if g := logstest.GroupOf(t, log); g != gid {
		t.Errorf("the log: expected the folder's group %d after the mend, got %d", gid, g)
	}
}
