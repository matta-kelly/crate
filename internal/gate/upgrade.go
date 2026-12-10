package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// A worker lives as long as its queue is busy, and a busy queue never lets it end, so it would keep the binary it
// started with for ever, past each release installed after it. crate's install is a folder per version, beside a link
// named current that names the one in use (/usr/local/lib/crate/<version>, /usr/local/lib/crate/current: how a
// node's install lays it out). A worker started from <root>/<version>/bin/crate looks at <root>/current between its
// runs: when it names another version, the worker takes no more runs, finishes those it has, and replaces itself with
// the current release's binary, same process, same unit, same arguments.

// currentLink is the link beside an install's versions that names the one in use.
const currentLink = "current"

// upgrade is the install's own check: the binary of the current release when it is not the one this process runs
// from, else "". A process not run from <root>/<version>/bin/crate, or with no link beside it, is never told to move.
func upgrade() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	return newerThan(self)
}

// newerThan is upgrade for the binary at self: the binary of the install that <install root>/current names, when it is
// another than self's.
func newerThan(self string) (string, error) {
	self, err := filepath.EvalSymlinks(self)
	if err != nil {
		return "", err
	}
	// self is <root>/<version>/bin/crate
	version := filepath.Dir(filepath.Dir(self))
	root := filepath.Dir(version)
	link := filepath.Join(root, currentLink)
	if _, err := os.Lstat(link); err != nil {
		if os.IsNotExist(err) {
			return "", nil // no link: an install that is not laid out as versions, or a build run by hand
		}
		return "", err
	}
	current, err := filepath.EvalSymlinks(link)
	if err != nil {
		return "", fmt.Errorf("%s: %w", link, err)
	}
	if current == version {
		return "", nil
	}
	binary := filepath.Join(current, "bin", filepath.Base(self))
	if info, err := os.Stat(binary); err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s names %s, which has no binary %s", link, current, binary)
	}
	return binary, nil
}

// reexec replaces this process with binary, run as it was: the same arguments, the same environment, the same open
// stdout and stderr, so a worker's unit sees one process that goes on. It returns only on an error.
func reexec(binary string) error {
	return execve(binary, append([]string{binary}, os.Args[1:]...), os.Environ())
}

// execve is syscall.Exec; a test replaces it.
var execve = syscall.Exec
