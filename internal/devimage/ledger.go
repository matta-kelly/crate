package devimage

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/record"
)

// The ledger: crate's own list of the dev images it made or pulled on this machine, never a copy of the store: each
// dev image Local put here, one <image>:<hash> a line, in
// $XDG_STATE_HOME/crate/dev-images. crate asks its own store about these tags by name (podman image exists), and never
// lists the store. A listing (podman images) reads every image of the store and its size, so it waits for any write to
// the store: a prune, an image rm or a build's commit holds that lock for as long as the write takes, and a call of
// crate that only wanted a name waited with it, past its limit. A lookup by name waits as well. It reads the images
// store, so it waits on images.lock for any process that holds that lock for write, and a listing waits on the same
// lock. (crate runs no container with a user namespace of its own, so no first run of an image copies and chowns its top
// layer under the lock, which was the longest holder.) No form of the call avoids that wait, so a caller keeps nothing
// else locked while it asks, and a lookup that passes its time is not an error: it is "not known yet"
// (process.ErrNotKnown), and its caller asks again (process.Await) or leaves the work for its next start (process.Once).

func ledgerPath() string { return filepath.Join(machine.StateHome(), "crate", "dev-images") }

// changeLedger changes the ledger's lines under its lock and writes them whole, by a rename. It writes nothing when
// change gives the lines it was given.
func changeLedger(change func(lines []string) []string) error {
	path := ledgerPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	have := readLedger()
	want := change(slices.Clone(have))
	if slices.Equal(have, want) {
		return nil
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(strings.Join(want, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readLedger is the ledger's lines; a machine with none has no dev image of crate's. A file that cannot be read, or
// holds a line that is no <image>:<hash>, is not mended by hand: it is made again empty, and the record says so
// (resetLedger). What the ledger forgot, crate makes or pulls again by its hash.
func readLedger() []string {
	data, err := os.ReadFile(ledgerPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	lines := strings.Fields(string(data))
	if err == nil && !slices.ContainsFunc(lines, func(l string) bool { return !validEntry(l) }) {
		return lines
	}
	return resetLedger(err)
}

// validEntry says a line is a dev image's tag: <image>:<16 hex>.
func validEntry(line string) bool {
	_, tag, ok := cutTag(line)
	return ok && hashTag.MatchString(tag)
}

// resetLedger makes the ledger empty again under its lock, once, and puts a line on the person's record
// ($XDG_STATE_HOME/crate/log.jsonl) that says why. It gives the lines the ledger then holds.
func resetLedger(cause error) []string {
	path := ledgerPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	lines := strings.Fields(string(data))
	if err == nil && !slices.ContainsFunc(lines, func(l string) bool { return !validEntry(l) }) {
		return lines // another call made it again first
	}
	reason := "the ledger of dev images was not a list of <image>:<hash>; it is made again empty, and each image is made or pulled again by its hash"
	if err != nil {
		reason = "the ledger of dev images could not be read (" + err.Error() + "); it is made again empty, and each image is made or pulled again by its hash"
	}
	if os.WriteFile(path, nil, 0o644) == nil {
		record.Append(record.Person(), record.Line{Layer: record.LayerCache}, record.Held, 0, record.Error,
			record.Detail{FailedCheck: record.Held, Reason: reason})
	}
	return nil
}

// note puts tag in the ledger, once.
func note(tag string) error {
	return changeLedger(func(lines []string) []string {
		if slices.Contains(lines, tag) {
			return lines
		}
		return append(lines, tag)
	})
}

// forget takes tag out of the ledger.
func forget(tag string) error {
	return changeLedger(func(lines []string) []string {
		return slices.DeleteFunc(lines, func(l string) bool { return l == tag })
	})
}

// noted is the hash of each of image's tags in the ledger.
func noted(image string) []string {
	var hashes []string
	for _, ref := range readLedger() {
		if repo, tag, ok := cutTag(ref); ok && repo == image && hashTag.MatchString(tag) {
			hashes = append(hashes, tag)
		}
	}
	return hashes
}
