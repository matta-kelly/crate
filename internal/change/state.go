package change

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/state"
)

// dir is the notes crate keeps of a change for as long as it owns anything. It is outside the folder, since crate still
// acts on a change whose folder is gone. Beside it is the lock of each name, whose time is the name's last use.
func dir(id ID) string {
	home, _ := state.Home()
	return filepath.Join(home, "crate", "changes", string(id))
}

func lockFile(name string) string { return dir(ID(name)) + ".lock" }

// Held is a change's name, locked. A slice, a network, its DNS file and routes are all by name, so one lock holds the name,
// whoever has it. The commands that run in the change share it. Whoever makes, starts, stops or removes anything is alone.
type Held struct {
	ID    ID
	Name  string
	file  *os.File
	alone bool
}

// Hold takes the lock of the name for the change, alone or beside others that are not, and waits for it until ctx ends.
func Hold(ctx context.Context, id ID, name string, alone bool) (*Held, error) {
	if id == "" || name == "" {
		return nil, errors.New("a change with no id or no name has no lock")
	}
	how := map[bool]int{false: syscall.LOCK_SH, true: syscall.LOCK_EX}[alone]
	for {
		if err := os.MkdirAll(dir(id), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(lockFile(name), os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return nil, err
		}
		if err = syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err == nil {
			// the file may have gone with a change since it was opened: a lock of that one holds nobody
			mine, _ := f.Stat()
			if now, err := os.Stat(f.Name()); err == nil && os.SameFile(mine, now) {
				return &Held{ID: id, Name: name, file: f, alone: alone}, nil
			}
		}
		f.Close()
		if time.Sleep(20 * time.Millisecond); ctx.Err() != nil {
			return nil, fmt.Errorf("%s is in use: %w", name, ctx.Err())
		}
	}
}

// Share turns the lock into a command's, and notes its use: a command does it again at its end. The kernel does it in one
// step, so nobody comes between.
func (h *Held) Share() error {
	h.alone = false
	_ = os.Chtimes(h.file.Name(), time.Now(), time.Now())
	return syscall.Flock(int(h.file.Fd()), syscall.LOCK_SH)
}

// Release lets go of the lock.
func (h *Held) Release() { h.file.Close() }

// Note is one of a change's notes, "" for none or one not read: then what it says is done is done again.
func Note(id ID, name string) string {
	data, _ := os.ReadFile(filepath.Join(dir(id), name))
	return string(data)
}

// SetNote writes a note. Only one who is alone in the change writes one.
func (h *Held) SetNote(name, text string) error {
	if !h.alone {
		return fmt.Errorf("the note %s of %s is not written by one who is not alone in it", name, h.Name)
	}
	return state.Write(filepath.Join(dir(h.ID), name), []byte(text))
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

// The notes of where a change was: the folder it was last used from with its git directory, a line each, and the first
// and the last look that found no folder.
const folderNote, absentNote = "folder", "absent"

// At is what the note of the folder holds for the change.
func (h Home) At() string { return h.Folder + "\n" + h.Admin }

// Moved says that the note of the change's folder is of another one, or none.
func (h Home) Moved() bool { return Note(h.ID, folderNote) != h.At() }

// Settle notes the change's folder.
func (h *Held) Settle(home *Home) error { return h.SetNote(folderNote, home.At()) }

// Seen says that somebody uses the change now, so it is there: a week with no folder begins again.
func Seen(id ID) error {
	if err := os.Remove(filepath.Join(dir(id), absentNote)); !missing(err) {
		return err
	}
	return nil
}

// Looked keeps what Decide found of the folder, for the next look.
func (h *Held) Looked(a Action) error {
	if a.Absent.IsZero() {
		return Seen(h.ID)
	}
	return h.SetNote(absentNote, a.Absent.Format(time.RFC3339)+" "+a.Looked.Format(time.RFC3339))
}

// Forget takes the change's state away, once crate owns nothing of it.
func (h *Held) Forget() error {
	return errors.Join(os.RemoveAll(dir(h.ID)), os.Remove(h.file.Name()))
}
