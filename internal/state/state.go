// Package state is how crate keeps a fact on disk: the folder its machine state is in, the lock that lets one process
// at a time change it, and the write that a reader never sees half of.
package state

import (
	"os"
	"path/filepath"
	"syscall"
)

// Home is $XDG_STATE_HOME, or ~/.local/state when it is unset. With no home folder it gives the error, and the path
// .local/state.
func Home() (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".local", "state"), err
}

// Lock takes the lock file path, and makes its folder. It waits for another holder, or, when it must not wait, gives
// syscall.EWOULDBLOCK. The lock is freed when the process ends, or by the func it gives.
func Lock(path string, wait bool) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// Write writes the file whole: beside itself as path.new, then a rename. Its caller holds the file's lock.
func Write(path string, data []byte) error {
	if err := os.WriteFile(path+".new", data, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}
