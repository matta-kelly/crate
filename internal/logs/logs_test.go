package logs_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/matta-kelly/crate/internal/logs"
)

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode() & (os.ModePerm | os.ModeSetgid)
}

// A repo's folder is made 2750 and a log 0640 under the root, whatever the umask, and the root is left as it is.
func TestARepoFolderAndALogAreMadeWithTheLogsModes(t *testing.T) {
	root := t.TempDir()
	t.Setenv(logs.RootEnv, root)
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
	if got := mode(t, filepath.Join(logs.Dir("dazoo"), "check-1.log")); got != logs.FileMode {
		t.Errorf("the log: expected %v, got %v", logs.FileMode, got)
	}
	if got := mode(t, root); got == logs.DirMode {
		t.Errorf("the root is dazoo's, not crate's: expected it untouched, got %v", got)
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
	if got := mode(t, dir); got != logs.DirMode {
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
