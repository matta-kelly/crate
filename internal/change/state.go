// Package change is what crate knows of one change: whether its folder is there, what in it is unsaved, who uses it now,
// and what may be done with what it runs. A change is its folder's real, absolute path, and nothing else: that path is the
// label on all crate makes for it, and the key of its notes. It reads git, the disk and its own small state, and nothing of
// podman.
package change

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/state"
)

// dir is the notes crate keeps of the change at folder for as long as it owns anything. It is outside the folder, since
// crate still acts on a change whose folder is gone. A path is too long, and has slashes, for a file's name: its hash is not.
func dir(folder string) string { return at(fmt.Sprintf("%x", sha256.Sum256([]byte(folder)))[:32]) }

func at(name string) string {
	home, _ := state.Home()
	return filepath.Join(home, "crate", "changes", name)
}

// lockFile is the lock of a name, beside the notes. Its time is the name's last use. It is never removed: one who waits
// for a file that went would hold a lock that nobody else sees.
func lockFile(name string) string { return at(name + ".lock") }

// Held is a change's name, locked. A slice, a network, its DNS file and routes are all by name, so one lock holds the name,
// whoever has it. The commands that run in the change share it. Whoever makes, stops or removes anything is alone. Who
// only starts something again takes a turn among those who share it (Turn).
type Held struct {
	Folder string // the change
	Name   string
	file   *os.File
	alone  bool // in the name, or in its turn
	mu     sync.Mutex
	works  map[string]*work // what goes on under a note now (While)
}

// Hold takes the lock of the name for the change, alone or beside others that are not, and waits for it until ctx ends.
func Hold(ctx context.Context, folder, name string, alone bool) (*Held, error) {
	if folder == "" || name == "" {
		return nil, errors.New("a change with no folder or no name has no lock")
	}
	if err := os.MkdirAll(at(""), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockFile(name), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	how := map[bool]int{false: syscall.LOCK_SH, true: syscall.LOCK_EX}[alone]
	for syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB) != nil {
		if time.Sleep(20 * time.Millisecond); ctx.Err() != nil {
			f.Close()
			return nil, fmt.Errorf("%s is in use: %w", name, ctx.Err())
		}
	}
	return &Held{Folder: folder, Name: name, file: f, alone: alone}, nil
}

// Turn does what each of those who share the name may find to do, by one after the other: who comes later finds it done.
func (h *Held) Turn(do func() error) error {
	release, err := state.Lock(at(h.Name+".turn"), true)
	if err != nil {
		return err
	}
	defer release()
	h.alone = true
	defer func() { h.alone = false }()
	return do()
}

// Users are the commands that hold a name's lock now, for one who does not. The lock itself says whether there are any. Who
// they are is in the kernel's list of all locks, which may miss one while others come and go.
func Users(name string) (users []string) {
	for range 5 {
		lock, err := state.Lock(lockFile(name), false)
		if err == nil {
			lock()
			return nil
		}
		if users = listed(name); len(users) > 0 {
			return users
		}
		time.Sleep(10 * time.Millisecond)
	}
	return []string{"a crate command"}
}

func listed(name string) (users []string) {
	file, err := os.Stat(lockFile(name))
	locks, _ := os.ReadFile("/proc/locks")
	if err != nil {
		return nil
	}
	inode := fmt.Sprintf(":%d", file.Sys().(*syscall.Stat_t).Ino)
	for line := range strings.Lines(string(locks)) {
		lock := strings.Fields(line) // its number, FLOCK (-> for one who waits), ADVISORY, how, the pid and the file
		if len(lock) < 6 || lock[1] != "FLOCK" || !strings.HasSuffix(lock[5], inode) || lock[4] == strconv.Itoa(os.Getpid()) {
			continue
		}
		open, _ := filepath.Glob("/proc/" + lock[4] + "/fd/*")
		if !slices.ContainsFunc(open, func(fd string) bool { is, err := os.Stat(fd); return err == nil && os.SameFile(is, file) }) {
			continue // another disk has a file of this number
		}
		line, _ := os.ReadFile("/proc/" + lock[4] + "/cmdline")
		text := strings.Join(strings.Fields(strings.ReplaceAll(string(line), "\x00", " ")), " ")
		if _, args, more := strings.Cut(text, " "); more {
			users = append(users, fmt.Sprintf("crate %.60s (pid %s)", args, lock[4]))
		}
	}
	return users
}

// Share turns the lock into a command's, and notes its use: a command does it again at its end. The kernel does it in one
// step, so nobody comes between.
func (h *Held) Share() error {
	h.alone = false
	h.Used()
	return syscall.Flock(int(h.file.Fd()), syscall.LOCK_SH)
}

// Used notes a use of the name.
func (h *Held) Used() { _ = os.Chtimes(h.file.Name(), time.Now(), time.Now()) }

// Release lets go of the lock.
func (h *Held) Release() { h.file.Close() }

// Note is one of a change's notes, "" for none or one not read: then what it says is done is done again.
func Note(folder, name string) string {
	data, _ := os.ReadFile(filepath.Join(dir(folder), name))
	return string(data)
}

// SetNote writes a note. Only one who is alone in the change writes one.
func (h *Held) SetNote(name, text string) error {
	if !h.alone {
		return fmt.Errorf("the note %s of %s is not written by one who is not alone in it", name, h.Name)
	}
	err := os.MkdirAll(dir(h.Folder), 0o755)
	if err == nil {
		err = state.Write(filepath.Join(dir(h.Folder), name), []byte(text))
	}
	return err
}

// While does some work with its note away, and writes the note only once the work has passed: a step that did not finish,
// by an error or a kill, is not done. Work that goes on side by side under one note is done once all of it is.
func (h *Held) While(name, text string, do func() error) error {
	h.mu.Lock()
	if h.works == nil {
		h.works = map[string]*work{}
	}
	mine := h.works[name]
	if mine == nil {
		mine = &work{}
		h.works[name] = mine
	}
	mine.now++
	err := h.SetNote(name, "")
	h.mu.Unlock()
	if err == nil {
		err = do()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	mine.failed = mine.failed || err != nil
	if mine.now--; mine.now > 0 {
		return err
	}
	delete(h.works, name)
	if !mine.failed {
		err = h.SetNote(name, text)
	}
	return err
}

// work is what goes on under one note now: how much, and whether any of it failed.
type work struct {
	now    int
	failed bool
}

// NameNote is the name of all the change runs, kept from its first up to its end, so an edit of crate.toml's name leaves
// nothing of it under another one. absentNote is the first and the last look that found no folder.
const NameNote, absentNote = "name", "absent"

// Seen says that somebody uses the change now, so it is there: a week with no folder begins again.
func Seen(folder string) error {
	if err := os.Remove(filepath.Join(dir(folder), absentNote)); !missing(err) {
		return err
	}
	return nil
}

// Looked keeps what Decide found of the folder, for the next look.
func (h *Held) Looked(a Action) error {
	if a.Absent.IsZero() {
		return Seen(h.Folder)
	}
	return h.SetNote(absentNote, a.Absent.Format(time.RFC3339)+" "+a.Looked.Format(time.RFC3339))
}

// Forget takes the change's notes away, once crate owns nothing of it.
func (h *Held) Forget() error { return os.RemoveAll(dir(h.Folder)) }

func missing(err error) bool { return errors.Is(err, fs.ErrNotExist) }

// Sent is a change that crate land sent to the queue, kept until crate tells its owner that it landed. It is no note of the
// change, as a down takes those away.
type Sent struct{ Folder, Sha, Repo string }

func sentFile(folder string) string { return filepath.Join(at("sent"), filepath.Base(dir(folder))) }

// Keep keeps it, in the place of what the folder sent before.
func (s Sent) Keep() error {
	if err := os.MkdirAll(at("sent"), 0o755); err != nil {
		return err
	}
	return state.Write(sentFile(s.Folder), []byte(s.Sha+"\n"+s.Repo+"\n"+s.Folder))
}

// Told forgets what the folder sent.
func Told(folder string) { _ = os.Remove(sentFile(folder)) }

// AllSent is what each folder that is there sent last.
func AllSent() (all []Sent) {
	files, _ := filepath.Glob(at("sent") + "/*")
	for _, file := range files {
		text, _ := os.ReadFile(file)
		if f := strings.SplitN(string(text), "\n", 3); len(f) == 3 {
			if there, err := There(f[2]); there || err != nil {
				all = append(all, Sent{Sha: f[0], Repo: f[1], Folder: f[2]})
			}
		}
	}
	return all
}

// Rounded notes that a round looked at each change, and did what it says.
func Rounded() error {
	if err := os.MkdirAll(at(""), 0o755); err != nil {
		return err
	}
	return state.Write(at("round"), nil)
}

// LastRound is when one did last.
func LastRound() (last time.Time) {
	if info, err := os.Stat(at("round")); err == nil {
		last = info.ModTime()
	}
	return last
}
