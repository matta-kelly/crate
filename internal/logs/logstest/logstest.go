// Package logstest makes the folder a test of the logs needs: a root like dazoo's /var/log/crate, setgid, in a group the
// account is in and is not its primary group, so a file made in it can have the folder's group only by inheriting it.
package logstest

import (
	"os"
	"syscall"
	"testing"

	"github.com/matta-kelly/crate/internal/logs"
)

// Root makes the root, points the logs at it, and gives its group id. A test of the group needs an account in a group
// besides its primary one; with none, the test says so and stops.
func Root(t *testing.T) (root string, gid int) {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	gid = -1
	for _, g := range groups {
		if g != os.Getgid() {
			gid = g
			break
		}
	}
	if gid < 0 {
		t.Skip("this test needs an account that is in a group besides its primary one (as assembly is in crate-logs): it checks that a log has the folder's group, not the process's")
	}
	root = t.TempDir()
	if err := os.Chown(root, -1, gid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, logs.DirMode); err != nil {
		t.Fatal(err)
	}
	t.Setenv(logs.RootEnv, root)
	return root, gid
}

// GroupOf is a file's group id.
func GroupOf(t *testing.T, path string) int {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return int(info.Sys().(*syscall.Stat_t).Gid)
}
