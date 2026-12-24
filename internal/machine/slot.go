package machine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/state"
)

// Hold takes one of the kind's places for the system in folder, of as many as the machine file counts, and waits for one
// until ctx ends. A place is a file, locked by who is in it, so one that dies frees it. Its text is who was in it last, and
// left is the folder of that when it is another. A place that nobody locks is still taken while its last folder stays.
func (m *ceiling) Hold(ctx context.Context, kind, system, folder string, stays func(folder string) bool) (release func(), left string, err error) {
	home, _ := state.Home()
	var places []string
	for i := range map[string]int{Check: m.cfg.Count.Check, Postsubmit: m.cfg.Count.Postsubmit, Attempt: m.cfg.Count.Attempt}[kind] {
		places = append(places, filepath.Join(home, "crate", "slots", kind+"-"+strconv.Itoa(i+1)))
	}
	read := func(place string) string { text, _ := os.ReadFile(place); return string(text) }
	own := system + " " + folder
	for {
		if at := slices.IndexFunc(places, func(p string) bool { return read(p) == own }); at >= 0 {
			places = places[at : at+1] // one system never has two
		}
		var holders []string
		for _, place := range places {
			release, err := state.Lock(place, false)
			if err != nil && !errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, "", fmt.Errorf("machine: hold %s: %w", kind, err)
			}
			last := read(place)
			who, left, _ := strings.Cut(last, " ")
			holders = append(holders, who)
			if err != nil {
				continue
			}
			if last == own {
				return release, "", nil
			}
			if last == "" || !stays(left) {
				return release, left, os.WriteFile(place, []byte(own), 0o644)
			}
			release()
		}
		select {
		case <-ctx.Done():
			return nil, "", fmt.Errorf("machine: hold %s: count %d, limit %s: held by %s", kind, len(places), limit.Hold(), strings.Join(holders, ", "))
		case <-time.After(50 * time.Millisecond):
		}
	}
}
