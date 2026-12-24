package machine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/state"
)

// The machine's health: crate's own failures in a row (errors, never a change's fail), and the pause they make. After
// PauseAfter errors in a row no check starts, so a sick machine never turns its own failure into a verdict on a change.
// A pass sets the count back and ends a pause; so does a probe that passes (crate apply). It is one file for every repo
// of the machine's user: $XDG_STATE_HOME/crate/health.json.

// PauseAfter is how many errors in a row pause the machine.
const PauseAfter = 3

// Health is the machine's run of errors and its pause: Paused is the last error's text, "" while it runs.
type Health struct {
	Errors int       `json:"errors"`
	Paused string    `json:"paused,omitempty"`
	Since  time.Time `json:"since,omitzero"` // when it paused
}

func healthPath() string {
	home, _ := state.Home()
	return filepath.Join(home, "crate", "health.json")
}

// ReadHealth is the machine's health; none is a machine that runs.
func ReadHealth() (Health, error) {
	var h Health
	data, err := os.ReadFile(healthPath())
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	if err := json.Unmarshal(data, &h); err != nil {
		return h, fmt.Errorf("%s: %w", healthPath(), err)
	}
	return h, nil
}

// Erred counts one error, why, and pauses the machine at the PauseAfter-th in a row. It gives the health after.
func Erred(why string) (Health, error) {
	return changeHealth(func(h *Health) {
		h.Errors++
		if h.Errors >= PauseAfter && h.Paused == "" {
			h.Paused, h.Since = why, time.Now().UTC()
		}
	})
}

// Passed says the machine ran a check through: the count goes back to 0 and a pause ends.
func Passed() error {
	_, err := changeHealth(func(h *Health) { *h = Health{} })
	return err
}

// changeHealth changes the health under its lock and writes it whole, by a rename.
func changeHealth(change func(*Health)) (Health, error) {
	unlock, err := state.Lock(filepath.Join(filepath.Dir(healthPath()), "health.lock"), true)
	if err != nil {
		return Health{}, err
	}
	defer unlock()
	h, err := ReadHealth()
	if err != nil {
		return h, err
	}
	change(&h)
	data, err := json.Marshal(h)
	if err != nil {
		return h, err
	}
	return h, state.Write(healthPath(), append(data, '\n'))
}

// Probe asks podman what a check needs of it, each within limit.Podman: its info, its image store (a name looked up,
// never a listing: a listing waits for a prune or a build that writes the store, and is no sign that the machine is
// sick), and a network made and removed. nil is a machine that answers.
func Probe(ctx context.Context) error {
	network := "crate-probe-" + strconv.Itoa(os.Getpid())
	calls := [][]string{
		{"info", "--format", "{{.Host.Arch}}"},
		{"image", "exists", "crate-probe"}, // exit 1 is "no such image": the store opened and answered
		{"network", "create", network},
		{"network", "rm", "--force", network},
	}
	for _, args := range calls {
		// a store that is busy has not answered yet, and a busy store is a working one: not known yet is a pass
		if _, err := process.Lookup(ctx, process.Call{Prog: "podman", Args: args, Limit: limit.Podman()}); err != nil &&
			!(args[0] == "image" && (process.ExitCode(err) == 1 || errors.Is(err, process.ErrNotKnown))) {
			if args[0] == "network" {
				_, _ = process.Output(context.Background(), process.Call{Prog: "podman", Args: []string{"network", "rm", "--force", network},
					Limit: limit.Podman()})
			}
			return err
		}
	}
	return nil
}
