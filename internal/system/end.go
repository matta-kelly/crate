package system

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/process"
)

// How a workspace ends: by its owner (Down), once it landed (Land), as a check (End, check.go), or by the timer (Stop, Remove).
// All but a stop go by Remove, with a proof that the change ended.

// Down ends the change for its owner: all it runs and its data, never its folder, and nothing that is not its own. With
// left, it is asked for from outside, and ends only a change that no folder is there for.
func (s *System) Down(ctx context.Context, left bool) error {
	held, err := s.lock(ctx, true)
	if err != nil {
		return err
	}
	defer held.Release()
	proof := change.Asked(s.spec.Checkout)
	if left {
		if proof, err = change.Left(s.spec.Checkout); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limit.Up())
	defer cancel()
	if err := Remove(ctx, held, proof, s.spec.Router, s.out()); err != nil {
		return err
	}
	things, err := Inventory(ctx)
	if theirs := others(things, s.spec.Checkout, s.spec.Name); err == nil && !left && len(theirs) > 0 {
		return conflict(s.spec.Name, theirs)
	}
	return err
}

// ErrLeft is why a change whose folder went is not all gone.
var ErrLeft = errors.New("not all that ran for it")

// Land ends the change whose folder landed, sent as the one commit and on main as the other: its folder and its branch, then
// all it runs and its data. Else it is kept, and the error says why: so too when anything whose name begins with its name is
// of no folder, as each part is that crate made before it gave labels: nothing ends that once the folder is gone. ErrLeft is
// of a folder that went, and
// nil is that all of it was looked for and is gone. What is read before the lock only saves a wait for it.
func (s *System) Land(ctx context.Context, sent, as string) error {
	if _, err := change.Landed(s.spec.Checkout, sent, as); err != nil {
		return err
	}
	held, err := s.lock(ctx, true)
	if err != nil {
		return err
	}
	defer held.Release()
	ctx, cancel := context.WithTimeout(ctx, limit.Up())
	defer cancel()
	things, err := Inventory(ctx)
	theirs := slices.DeleteFunc(slices.Clone(things), func(t Thing) bool {
		return t.Folder() != "" || t.Name != s.spec.Name && !strings.HasPrefix(t.Name, s.spec.Name+"-")
	})
	if err == nil && len(theirs) > 0 {
		err = conflict(s.spec.Name, theirs)
	}
	if err == nil {
		err = Stop(ctx, held, things) // so that nothing of it writes in the folder from here
	}
	if err != nil {
		return err
	}
	proof, err := change.Landed(s.spec.Checkout, sent, as)
	if err == nil {
		err = held.RemoveFolder(proof)
	}
	if err != nil {
		return err
	}
	err = Remove(ctx, held, proof, s.spec.Router, s.out())
	if things, asked := Inventory(ctx); asked != nil {
		err = errors.Join(err, asked)
	} else {
		for _, t := range Of(things, s.spec.Checkout) {
			err = errors.Join(err, fmt.Errorf("the %s %s is still there", t.Kind, t.Name))
		}
	}
	if err != nil {
		return fmt.Errorf("%w: crate down %s ends the rest\n%w", ErrLeft, s.spec.Checkout, err)
	}
	return nil
}

// Stop stops all that runs of the change held. Its data stays.
func Stop(ctx context.Context, held *change.Held, things []Thing) error {
	return held.While(wholeNote, change.Note(held.Folder, wholeNote), func() (err error) {
		for _, t := range Of(things, held.Folder) {
			how := map[string]string{podKind: "pod stop -t 10", containerKind: "stop -t 0"}[t.Kind] // a tools member only sleeps
			if t.Running {
				err = errors.Join(err, podman(ctx, io.Discard, append(strings.Fields(how), t.Ref)...))
			}
		}
		return err
	})
}

// drop removes one thing.
func drop(ctx context.Context, t Thing, out io.Writer) error {
	how := map[string]string{podKind: "pod rm -f -t 10", containerKind: "rm -f -v -t 0", halfKind: "rm -f", volumeKind: "volume rm", networkKind: "network rm"}
	args := append(strings.Fields(how[t.Kind]), t.Ref)
	if t.Labels[appLabel] != "" { // a dev server has nothing to end well, and may not hear that it should
		args = []string{"pod", "rm", "-f", "-t", "0", t.Ref}
	}
	if podman(ctx, out, args...) == nil {
		return nil
	}
	if err := podman(ctx, out, args...); err != nil { // what a killed podman took half apart fails to go once
		return fmt.Errorf("the %s %s is still there: %w", t.Kind, t.Name, err)
	}
	return nil
}

// Remove removes all that the ended change owns, its data too, but the bases of a check whose folder is there.
func Remove(ctx context.Context, held *change.Held, proof change.Ended, router Router, out io.Writer) error {
	if err := proof.Of(held); err != nil {
		return err
	}
	all, err := Inventory(ctx)
	if err != nil {
		return err
	}
	if err := held.While(wholeNote, "", func() error { return dropAll(ctx, held, all, router, out) }); err != nil {
		return err
	}
	kept := "" // a check's bases, for the next one in its folder
	if there, err := change.There(held.Folder); err == nil && there && isCheck(change.Note(held.Folder, kindNote)) {
		kept = change.Note(held.Folder, basesNote)
	}
	// its volumes are left, but those that podman removed with a pod
	all, err = list(ctx, volumeKind, []string{"volume", "ls", "--filter", "label=" + folderLabel + "=" + held.Folder})
	for _, t := range Of(all, held.Folder) {
		if !slices.Contains(strings.Fields(kept), t.Name) {
			err = errors.Join(err, drop(ctx, t, out))
		}
	}
	if change.Note(held.Folder, passedNote) != "" {
		err = errors.Join(err, podman(ctx, out, "secret", "rm", "--ignore", passedSecret(held.Name)))
	}
	if err == nil {
		err = held.Forget()
	}
	if err == nil && kept != "" {
		err = held.SetNote(basesNote, kept)
	}
	return err
}

// dropAll drops all of a workspace but its data. Its network and podman's DNS file of that are one thing here: a podman
// that is killed can leave the file when the network goes, and in any later network with the same addresses it answers
// with a dead one. Its volumes go after this (Remove), so a change whose file is still there is found again.
//
// What has no label is the change's by its name alone: a half-made container, the slice, the routes, the DNS file, the
// fetched folder and the secrets. So none of that goes while a thing that is not the change's has the name.
func dropAll(ctx context.Context, held *change.Held, all []Thing, router Router, out io.Writer) (err error) {
	mine, own := Of(all, held.Folder), len(others(all, held.Folder, held.Name)) == 0
	if own {
		halves := []string{held.Name + "-tools"}
		for _, t := range mine {
			if t.Kind == podKind {
				halves = append(append(halves, strings.Fields(t.Labels[containersLabel])...), fmt.Sprintf("%.12s-infra", t.Ref))
			}
		}
		for _, t := range all {
			if t.Kind == halfKind && slices.Contains(halves, t.Name) {
				err = errors.Join(err, drop(ctx, t, out))
			}
		}
	}
	left := make([]error, len(mine))
	var each sync.WaitGroup
	for i, t := range mine {
		if t.Kind != volumeKind && t.Kind != networkKind {
			each.Go(func() { left[i] = drop(ctx, t, out) })
		}
	}
	each.Wait()
	if err = errors.Join(err, errors.Join(left...)); err != nil {
		return err
	}
	if own { // the slice stops first: in it, the netavark of a podman that was killed may still write the file
		if router != nil {
			err = router.Remove(held.Name, held.Name)
		}
		err = errors.Join(err, machine.Default().StopSlice(cmp.Or(change.Note(held.Folder, kindNote), Work), held.Name),
			dropNoted(ctx, held, secretsNote, nil, out), dropNoted(ctx, held, imagesNote, nil, out), os.RemoveAll(fetchedDir(held.Name)))
	}
	for _, t := range mine {
		if t.Kind == networkKind {
			err = errors.Join(err, drop(ctx, t, out))
		}
	}
	if err != nil || !own {
		return err
	}
	if _, there := lookup(ctx, "network", "exists", held.Name); process.ExitCode(there) != 1 {
		return there // a network that is there keeps its file
	}
	root, err := lookup(ctx, "info", "--format", "{{.Store.RunRoot}}")
	if err != nil {
		return err
	}
	dns := filepath.Join(strings.TrimSpace(root), "networks", "aardvark-dns")
	if err := os.Remove(filepath.Join(dns, held.Name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// podman's DNS server reads its files again when told, and ends when there are none. A podman that was killed can leave
	// it in an outside network that has ended, where nobody asks it: untold, it would be the server of each network from then on
	text, _ := os.ReadFile(filepath.Join(dns, "aardvark.pid"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(text)))
	if name, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); pid > 0 && string(name) == "aardvark-dns\n" {
		_ = syscall.Kill(pid, syscall.SIGHUP) // one that ended by itself since needs no word
	}
	return nil
}

// dropNoted removes the podman secrets that the change's plays made, or the images its check built, by the note that names
// them, but those in keep. They have no label.
func dropNoted(ctx context.Context, held *change.Held, note string, keep []string, out io.Writer) error {
	gone := slices.DeleteFunc(strings.Fields(change.Note(held.Folder, note)), func(name string) bool { return slices.Contains(keep, name) })
	if len(gone) == 0 {
		return nil
	}
	return podman(ctx, out, append(map[string][]string{secretsNote: {"secret", "rm", "--ignore"}, imagesNote: {"image", "rm", "--ignore"}}[note], gone...)...)
}
