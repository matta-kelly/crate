package logs_test

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/matta-kelly/crate/internal/logs"
)

// ownGroup is a group this account may give: its own primary group, since a test may not make a group.
func ownGroup(t *testing.T) (name string, gid int) {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	g, err := user.LookupGroupId(u.Gid)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(g.Gid)
	return g.Name, n
}

func modeAndGroup(t *testing.T, path string) (os.FileMode, int) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode() & (os.ModePerm | os.ModeSetgid), int(info.Sys().(*syscall.Stat_t).Gid)
}

// A log folder is made 2750 and a log 0640, with the group, whatever the umask.
func TestAFolderAndALogAreMadeWithTheLogsModeAndGroup(t *testing.T) {
	name, gid := ownGroup(t)
	logs.Group = name
	syscall.Umask(0) // the widest umask: the modes are crate's, not the umask's
	dir := filepath.Join(t.TempDir(), "crate", "output")
	f, err := logs.Open(filepath.Join(dir, "check-1.log"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	for path, want := range map[string]os.FileMode{dir: logs.DirMode, filepath.Join(dir, "check-1.log"): logs.FileMode} {
		if mode, g := modeAndGroup(t, path); mode != want || g != gid {
			t.Errorf("%s: expected mode %v and group %d, got %v and %d", path, want, gid, mode, g)
		}
	}
	if mode, _ := modeAndGroup(t, filepath.Dir(dir)); mode != logs.DirMode {
		t.Errorf("expected the folder above made as a log folder too, got %v", mode)
	}
}

// A folder and its logs made before, with other modes, are taken to the logs' by Fix, and nothing else in the folder is
// touched.
func TestFixTakesAFolderAndItsLogsToTheLogsModeAndGroup(t *testing.T) {
	name, gid := ownGroup(t)
	logs.Group = name
	dir := t.TempDir()
	log, other := filepath.Join(dir, "a.log"), filepath.Join(dir, "queue.json")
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
	if mode, g := modeAndGroup(t, dir); mode != logs.DirMode || g != gid {
		t.Errorf("the folder: expected %v and %d, got %v and %d", logs.DirMode, gid, mode, g)
	}
	if mode, g := modeAndGroup(t, log); mode != logs.FileMode || g != gid {
		t.Errorf("the log: expected %v and %d, got %v and %d", logs.FileMode, gid, mode, g)
	}
	if mode, _ := modeAndGroup(t, other); mode != 0o644 {
		t.Errorf("a file that is no log: expected it left at 0644, got %v", mode)
	}
	if err := logs.Fix(filepath.Join(dir, "none"), ".log"); err != nil {
		t.Errorf("a folder that is not there is nothing to mend, got %v", err)
	}
}

// A machine with no such group yet has the modes, and no error: the group comes when it exists.
func TestAMachineWithoutTheGroupHasTheModesAlone(t *testing.T) {
	logs.Group = "crate-logs-that-does-not-exist"
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	if err := os.WriteFile(path, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := logs.Fix(dir, ".log"); err != nil {
		t.Fatal(err)
	}
	if mode, _ := modeAndGroup(t, path); mode != logs.FileMode {
		t.Errorf("expected 0640, got %v", mode)
	}
}
