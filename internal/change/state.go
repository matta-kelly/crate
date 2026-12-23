package change

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/machine"
)

// The state crate keeps of a change, for as long as it owns anything: a folder of small files by its id, outside its
// checkout, since crate still acts on a change whose folder is gone.
//
//	level   the lock of every verb and the timer, while it acts
//	use     the lock of the commands that run in it, shared; its time is the last use
//	absent  since when the id is in no worktree list
//	setup   the key [tools] setup last passed for
//	pass    the names up -e passed
func dir(id ID) string { return filepath.Join(machine.StateHome(), "crate", "changes", string(id)) }

// Held is a change's lock, held. Whoever makes, starts, stops or removes anything of the change holds it.
type Held struct {
	ID    ID
	level *os.File
	use   *os.File
	alone bool
}

// Hold takes the change's lock, and waits for whoever has it until ctx ends.
func Hold(ctx context.Context, id ID) (*Held, error) {
	if !validID.MatchString(string(id)) {
		return nil, fmt.Errorf("%q is no change's id", id)
	}
	level, err := lock(ctx, filepath.Join(dir(id), "level"), syscall.LOCK_EX)
	if err != nil {
		return nil, err
	}
	return &Held{ID: id, level: level}, nil
}

// Alone waits until no command runs in the change. Whoever stops it, makes a part of it again or changes what a command
// reads, does so alone.
func (h *Held) Alone(ctx context.Context) error {
	if h.alone {
		return nil
	}
	use, err := lock(ctx, filepath.Join(dir(h.ID), "use"), syscall.LOCK_EX)
	if err != nil {
		return err
	}
	h.use, h.alone = use, true
	return nil
}

// Share turns the lock into a command's: others may use the change beside it, and nobody stops or changes it until
// Release. The level lock goes last, so nobody comes between.
func (h *Held) Share(ctx context.Context) error {
	if h.alone {
		if err := syscall.Flock(int(h.use.Fd()), syscall.LOCK_SH); err != nil {
			return err
		}
		h.alone = false
	} else {
		use, err := lock(ctx, filepath.Join(dir(h.ID), "use"), syscall.LOCK_SH)
		if err != nil {
			return err
		}
		h.use = use
	}
	h.Touch()
	err := h.level.Close()
	h.level = nil
	return err
}

// Touch says the change is used now.
func (h *Held) Touch() {
	now := time.Now()
	path := filepath.Join(dir(h.ID), "use")
	if f, err := os.OpenFile(path, os.O_CREATE, 0o644); err == nil {
		f.Close()
	}
	_ = os.Chtimes(path, now, now)
}

// Release lets go of the lock.
func (h *Held) Release() {
	for _, f := range []*os.File{h.use, h.level} {
		if f != nil {
			f.Close()
		}
	}
	h.use, h.level, h.alone = nil, nil, false
}

// lock is path's lock. The file may have gone with the change while it waited: then the lock is of nothing, and it asks
// again.
func lock(ctx context.Context, path string, how int) (*os.File, error) {
	for {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
		if missing(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for {
			if err = syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err == nil {
				break
			}
			if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
				f.Close()
				return nil, err
			}
			select {
			case <-ctx.Done():
				f.Close()
				return nil, fmt.Errorf("the change is in use (%s): %w", filepath.Base(path), ctx.Err())
			case <-time.After(20 * time.Millisecond):
			}
		}
		mine, err1 := f.Stat()
		now, err2 := os.Stat(path)
		if err1 == nil && err2 == nil && os.SameFile(mine, now) {
			return f, nil
		}
		f.Close()
	}
}

// Note is one of the change's small files, "" when it is not there.
func (h *Held) Note(name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir(h.ID), name))
	if missing(err) {
		return "", nil
	}
	return string(data), err
}

// SetNote writes it whole; "" takes it away.
func (h *Held) SetNote(name, text string) error {
	path := filepath.Join(dir(h.ID), name)
	if text == "" {
		if err := os.Remove(path); !missing(err) {
			return err
		}
		return nil
	}
	if err := os.WriteFile(path+".new", []byte(text), 0o644); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// Forget takes the change's state away, once crate owns nothing of it. The locks stay held until Release.
func (h *Held) Forget() error { return os.RemoveAll(dir(h.ID)) }

// Used is the change's last up or run, Gone when crate keeps none.
func Used(id ID) Fact[time.Time] {
	info, err := os.Stat(filepath.Join(dir(id), "use"))
	if missing(err) {
		return Gone[time.Time]()
	}
	if err != nil {
		return Unknown[time.Time](err)
	}
	return Known(info.ModTime())
}

// Absent is since when the id is in no worktree list, Gone when it was in one at the last look.
func Absent(id ID) Fact[time.Time] {
	data, err := os.ReadFile(filepath.Join(dir(id), "absent"))
	if missing(err) {
		return Gone[time.Time]()
	}
	if err != nil {
		return Unknown[time.Time](err)
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if err != nil {
		return Unknown[time.Time](err)
	}
	return Known(at)
}

// NoteAbsent writes down that the id is in no worktree list since at; the zero time clears it.
func (h *Held) NoteAbsent(at time.Time) error {
	if at.IsZero() {
		return h.SetNote("absent", "")
	}
	return h.SetNote("absent", at.Format(time.RFC3339))
}
