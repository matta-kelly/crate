// Package logs is where a run's output and a change's log are kept: /var/log/crate/<repo>/, a folder of its own, never
// core's home. dazoo makes /var/log/crate (owned by crate's account, in the group crate-logs, mode 2750, setgid), so a
// folder crate makes under it and each file in it has that group, and the people in the group (the agents on assembly)
// read what a failed run's log_ref names. crate makes each <repo>/ (2750) and each log (0640) and keeps those modes
// (Fix, run by crate apply), but never the root: a machine without it is one dazoo has not declared, and a run that
// needs a log there is an error that says so (Ready), never a log written into core's home.
package logs

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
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

// Takes says that a log can be made in the repo's folder, by making a file there and removing it: nil, or why not.
func Takes(repo string) error {
	if err := Ready(repo); err != nil {
		return err
	}
	f, err := os.CreateTemp(Dir(repo), "door-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

// mkdir makes dir, one folder under the root, and mends its mode. It never sets the group or setgid itself: a folder made
// under the setgid root has both from it (that is how a file made in it has the group), and chmod(2) takes setgid off a
// folder when the process is not in the folder's group, as crate's workers are not until their user manager restarts.
func mkdir(dir string) error {
	if err := os.Mkdir(dir, 0o750); err != nil && !os.IsExist(err) {
		return err
	}
	return mendDir(dir)
}

// mendDir takes a folder to its mode: 0750, and setgid where crate may give it. chmod(2) clears setgid whatever the
// request when the caller is not in the folder's group, so a caller outside the group (a worker, until its user manager
// restarts) never asks for the mode when the folder has it, and never asks at all unless a bit is wrong; a caller in
// the group (crate apply, a service started with the account's groups) puts setgid back where it was lost.
func mendDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	have := info.Mode() & (os.ModePerm | os.ModeSetgid)
	want := dirMode(info.Mode(), inGroup(groupOf(info)))
	if have == want {
		return nil
	}
	return os.Chmod(dir, want)
}

// dirMode is the mode to give a folder that has current: 0750, with setgid when the caller is in the folder's group (and
// so may set it) or the folder has it already (and a chmod that does not ask for it would not take it off).
func dirMode(current os.FileMode, member bool) os.FileMode {
	if member || current&os.ModeSetgid != 0 {
		return DirMode
	}
	return 0o750
}

// inGroup says this process is in the group: its own, or one of its supplementary groups.
func inGroup(gid int) bool {
	if gid == os.Getegid() {
		return true
	}
	groups, _ := os.Getgroups()
	for _, g := range groups {
		if g == gid {
			return true
		}
	}
	return false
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

// quiet is how long a log is left alone before Fix replaces it: a run still writes one, and a copy would lose its tail.
const quiet = time.Minute

// Fix takes dir and each log in it (a file whose name ends in suffix) to the logs' modes and the folder's group,
// whatever they were made with. A log with another group (made when the folder was not setgid, or by a version that
// made it elsewhere) is copied into a new file made in place, which has the folder's group, and the new file is renamed
// over it: never a chgrp, which a process outside the group may not do. A folder that is not there is nothing to mend.
// It gives the first error, after it has tried every file.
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
	keep(mendDir(dir))
	dirInfo, err := os.Stat(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), suffix) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if info.Mode().Perm() != FileMode {
			keep(os.Chmod(path, FileMode))
		}
		if groupOf(info) != groupOf(dirInfo) && time.Since(info.ModTime()) > quiet {
			keep(regroup(path, info, dirInfo))
		}
	}
	return first
}

// regroup replaces a log with a copy made in place, so the copy has the folder's group. It keeps the log's time.
func regroup(path string, info, dirInfo os.FileInfo) error {
	tmp := path + ".new"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, FileMode)
	if err != nil {
		return err
	}
	in, err := os.Open(path)
	if err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	_, err = io.Copy(out, in)
	in.Close()
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		if fresh, serr := os.Stat(tmp); serr == nil && groupOf(fresh) != groupOf(dirInfo) {
			err = fmt.Errorf("%s: a file made in the folder has not the folder's group: the folder is not setgid, and only a member of its group may make it so", filepath.Dir(path))
		}
	}
	if err == nil {
		err = os.Chmod(tmp, FileMode)
	}
	if err == nil {
		err = os.Chtimes(tmp, info.ModTime(), info.ModTime())
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// groupOf is a file's group id, -1 when the system gives none.
func groupOf(info os.FileInfo) int {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(st.Gid)
	}
	return -1
}
