// Package logs makes the files of a run's output and a change's log, and keeps their owner, group and mode as one
// reader needs them. The people who read a failed run's log_ref are not the account that runs crate: its folders are
// readable by the group crate-logs and by none else (files 0640, folders 2750, setgid so a file made later has the
// group too), and no one else gains a read. The same code that makes a file mends one: Fix, run by crate apply, takes
// a folder and the logs in it that were made before, with another mode or another group, to these, so nothing is
// set by hand.
//
// The group is Group. A machine with no such group yet has the modes alone, which only crate's own account may read;
// Fix gives the group as soon as it exists.
package logs

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// Group is the group of the logs. A variable, for the tests, which have no right to make a group.
var Group = "crate-logs"

const (
	// FileMode is a log's mode: its owner writes, the group reads.
	FileMode os.FileMode = 0o640
	// DirMode is a log folder's: the owner writes, the group reads and enters, and setgid keeps the group in what is made in it.
	DirMode os.FileMode = 0o750 | os.ModeSetgid
)

// gid is the group's id; ok is false when the machine has no such group.
func gid() (int, bool) {
	g, err := user.LookupGroup(Group)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(g.Gid)
	return n, err == nil
}

// MkdirAll makes dir, and each folder above it that is missing, as log folders.
func MkdirAll(dir string) error {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil || d == filepath.Dir(d) {
			break
		}
		missing = append(missing, d)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	for _, d := range missing {
		if err := Dir(d); err != nil {
			return err
		}
	}
	return nil
}

// Dir takes a folder to DirMode and the group.
func Dir(dir string) error { return mend(dir, DirMode) }

// File takes a file to FileMode and the group.
func File(path string) error { return mend(path, FileMode) }

// mend sets the mode and, when the group exists, the group. A group the account may not give (it is not a member) is
// the error that says the machine is not as crate's accounts declare.
func mend(path string, mode os.FileMode) error {
	if g, ok := gid(); ok {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if st := groupOf(info); st != g {
			if err := os.Lchown(path, -1, g); err != nil {
				return err
			}
		}
	}
	return os.Chmod(path, mode) // after the group: a chown clears setgid on some systems
}

// Open opens a log for appending, made if it is missing, with its mode and group.
func Open(path string) (*os.File, error) {
	if err := MkdirAll(filepath.Dir(path)); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, FileMode)
	if err != nil {
		return nil, err
	}
	if err := File(path); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Create makes an empty log, with its mode and group.
func Create(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, FileMode)
	if err != nil {
		return err
	}
	f.Close()
	return File(path)
}

// Fix takes dir and each log in it (a file whose name ends in suffix, any file for "") to the mode and group the logs
// have, whatever they were made with. A folder that is not there is nothing to mend. It gives the first error, after it
// has tried every file.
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
	keep(Dir(dir))
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), suffix) {
			keep(File(filepath.Join(dir, e.Name())))
		}
	}
	return first
}
