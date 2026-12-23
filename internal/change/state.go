package change

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/machine"
)

// dir is the state crate keeps of a change for as long as it owns anything: its lock, whose time is the change's last
// use, and its notes. It is outside the folder, since crate still acts on a change whose folder is gone.
func dir(id ID) string { return filepath.Join(machine.StateHome(), "crate", "changes", string(id)) }

// Held is a change's one lock, held. The commands that run in the change share it. Whoever makes, starts, stops or removes
// anything of the change is alone, so nothing changes under a command.
type Held struct {
	ID    ID
	file  *os.File
	alone bool
}

// Hold takes the lock, alone or beside others that are not, and waits for it until ctx ends.
func Hold(ctx context.Context, id ID, alone bool) (*Held, error) {
	if id == "" {
		return nil, errors.New("a change with no id has no lock")
	}
	how := map[bool]int{false: syscall.LOCK_SH, true: syscall.LOCK_EX}[alone]
	for {
		if err := os.MkdirAll(dir(id), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(filepath.Join(dir(id), "lock"), os.O_CREATE|os.O_RDWR, 0o644)
		if missing(err) {
			continue // the change ended in between
		} else if err != nil {
			return nil, err
		}
		if err = syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err == nil {
			// the file may have gone with the change since it was opened: a lock of that one holds nobody
			mine, _ := f.Stat()
			if now, err := os.Stat(f.Name()); err == nil && os.SameFile(mine, now) {
				return &Held{ID: id, file: f, alone: alone}, nil
			}
		}
		f.Close()
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("change %s is in use: %w", id, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Share turns the lock into a command's, and says that the change is used now: a command says it again at its end. The
// kernel does it in one step, so nobody comes between.
func (h *Held) Share() error {
	h.alone = false
	_ = os.Chtimes(h.file.Name(), time.Now(), time.Now())
	return syscall.Flock(int(h.file.Fd()), syscall.LOCK_SH)
}

// Release lets go of the lock.
func (h *Held) Release() { h.file.Close() }

// Note is one of a change's notes, "" for none. One that cannot be read is none: a note only says that something is done,
// or since when, so without it the work is done again, or the week begins again.
func Note(id ID, name string) string {
	data, _ := os.ReadFile(filepath.Join(dir(id), name))
	return string(data)
}

// SetNote writes a note.
func (h *Held) SetNote(name, text string) error {
	return write(filepath.Join(dir(h.ID), name), text, os.Rename)
}

// While does some work with its note away, and writes the note only once the work has passed: a step that did not finish,
// by an error or a kill, is not done.
func (h *Held) While(name, text string, do func() error) error {
	err := h.SetNote(name, "")
	if err == nil {
		err = do()
	}
	if err == nil {
		err = h.SetNote(name, text)
	}
	return err
}

// Forget takes the change's state away, once crate owns nothing of it.
func (h *Held) Forget() error { return os.RemoveAll(dir(h.ID)) }

// write puts a whole file in place at once, by a rename or a link.
func write(path, text string, place func(from, to string) error) error {
	next := fmt.Sprintf("%s.%d", path, os.Getpid())
	defer os.Remove(next)
	if err := os.WriteFile(next, []byte(text), 0o644); err != nil {
		return err
	}
	return place(next, path)
}
