// Package logs is where a run's output and a change's log are kept: /var/log/crate/<repo>/, a folder of its own, never
// core's home. dazoo makes /var/log/crate (owned by crate's account, in the group crate-logs, mode 2750, setgid), so a
// folder crate makes under it and each file in it has that group, and the people in the group (the agents on assembly)
// read what a failed run's log_ref names. crate makes each <repo>/ (2750) and each log (0640) and keeps those modes
// (Fix, run by crate apply), but never the root: a machine without it is one dazoo has not declared, and a run that
// needs a log there is an error that says so (Ready), never a log written into core's home.
package logs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RootEnv names the variable that moves the root, for a test; unset, it is /var/log/crate.
const RootEnv = "CRATE_LOGS"

const (
	// FileMode is a log's mode: its owner writes, the group reads.
	FileMode os.FileMode = 0o640
	// DirMode is a log folder's: the owner writes, the group reads and enters, and setgid keeps the group in what is made in it.
	DirMode os.FileMode = 0o750 | os.ModeSetgid
)

// Root is the folder of all the logs.
func Root() string {
	if dir := os.Getenv(RootEnv); dir != "" {
		return dir
	}
	return "/var/log/crate"
}

// Dir is one repo's logs.
func Dir(repo string) string { return filepath.Join(Root(), repo) }

// Missing is the error of a machine with no root: it names the folder and where dazoo declares it.
func missing() error {
	return fmt.Errorf("the logs' folder %s is not on this machine: dazoo declares it (the folder /var/log/crate, group crate-logs, 2750), and crate never writes a log into the account's home", Root())
}

// Ready makes the repo's folder under the root, and is an error when the root is not there: the machine's own
// declaration is missing, and crate does not make up a place for the logs.
func Ready(repo string) error {
	if info, err := os.Stat(Root()); err != nil || !info.IsDir() {
		return missing()
	}
	return mkdir(Dir(repo))
}

// mkdir makes dir, one folder under the root, with the logs' folder mode.
func mkdir(dir string) error {
	if err := os.Mkdir(dir, 0o750); err != nil && !os.IsExist(err) {
		return err
	}
	return os.Chmod(dir, DirMode) // after the folder is made: setgid is the parent's, and umask cannot take it away here
}

// Open opens a log, for appending, made if it is missing, with the logs' mode. Its folder is made when it is the last
// one missing, so a folder whose parent is missing (a root dazoo has not made) is made no more than the root.
func Open(path string) (*os.File, error) {
	if err := os.Mkdir(filepath.Dir(path), 0o750); err != nil && !os.IsExist(err) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, FileMode)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, FileMode); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Create makes an empty log, with the logs' mode.
func Create(path string) error {
	f, err := Open(path)
	if err != nil {
		return err
	}
	f.Close()
	return os.Truncate(path, 0)
}

// Fix takes dir and each log in it (a file whose name ends in suffix) to the logs' modes, whatever they were made with.
// A folder that is not there is nothing to mend. It gives the first error, after it has tried every file.
func Fix(dir, suffix string) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var first error
	keep := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	keep(os.Chmod(dir, DirMode))
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), suffix) {
			keep(os.Chmod(filepath.Join(dir, e.Name()), FileMode))
		}
	}
	return first
}
