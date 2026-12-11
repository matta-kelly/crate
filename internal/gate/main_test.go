package gate

import (
	"os"
	"testing"

	"github.com/matta-kelly/crate/internal/logs"
)

// TestMain gives the package's tests an events folder of their own, so a fixture's copy to GitHub or publish never
// reaches a watcher of the real events.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "crate-gate-events-")
	if err != nil {
		panic(err)
	}
	os.Setenv(EventsEnv, dir)
	// the logs' root is the package's own: dazoo makes /var/log/crate on a node, and a test has no right to
	logsRoot, err := os.MkdirTemp("", "crate-gate-logs-")
	if err != nil {
		panic(err)
	}
	os.Setenv(logs.RootEnv, logsRoot)
	code := m.Run()
	os.RemoveAll(dir)
	os.RemoveAll(logsRoot)
	os.Exit(code)
}
