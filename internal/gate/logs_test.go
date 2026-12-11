package gate

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"github.com/matta-kelly/crate/internal/logs"
)

// A change's log is made 0640 with the logs' group, and FixLogs takes a log and a run's output made before, with other
// modes, to the same: crate apply runs it, so nothing is set by hand.
func TestAChangesLogAndARunsOutputHaveTheLogsModeAndFixLogsMendsThem(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	g, err := user.LookupGroupId(u.Gid)
	if err != nil {
		t.Fatal(err)
	}
	logs.Group = g.Name
	f := newFixture(t, "")
	sha := f.change("a change", map[string]string{"x": "1"})
	mode := func(path string) os.FileMode {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode() & (os.ModePerm | os.ModeSetgid)
	}
	if got := mode(f.repo.entryLog(sha)); got != logs.FileMode {
		t.Errorf("a change's log: expected %v, got %v", logs.FileMode, got)
	}
	if got := mode(filepath.Dir(f.repo.entryLog(sha))); got != logs.DirMode {
		t.Errorf("the queue's folder: expected %v, got %v", logs.DirMode, got)
	}
	old := filepath.Join(f.repo.outputDir(), "check-0000.log")
	if err := os.MkdirAll(f.repo.outputDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(f.repo.entryLog(sha), 0o644)
	if err := f.repo.FixLogs(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{old, f.repo.entryLog(sha)} {
		if got := mode(p); got != logs.FileMode {
			t.Errorf("%s: expected FixLogs to take it to %v, got %v", p, logs.FileMode, got)
		}
	}
	if got := mode(f.repo.outputDir()); got != logs.DirMode {
		t.Errorf("the output folder: expected %v, got %v", logs.DirMode, got)
	}
}
