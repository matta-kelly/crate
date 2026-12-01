package gate

import (
	"os"
	"testing"
)

// TestMain gives the package's tests an events folder of their own, so a fixture's copy to GitHub or publish never
// reaches a watcher of the real events.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "crate-gate-events-")
	if err != nil {
		panic(err)
	}
	os.Setenv(EventsEnv, dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
