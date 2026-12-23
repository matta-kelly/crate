package system_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/matta-kelly/crate/internal/change"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

// With no proof that the change held ended, a removal asks podman nothing, not even what there is.
func TestNothingIsRemovedWithoutAProof(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte("#!/bin/sh\necho \"$@\" >> "+calls+"\necho '[]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("XDG_STATE_HOME", dir)
	held, err := change.Hold(context.Background(), "aaaaaaaaaaaaaaaa", "opcnone", true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	routes := router.New(machine.Default())
	for name, proof := range map[string]change.Ended{"the zero proof": {}, "one of another change": change.Asked("bbbbbbbbbbbbbbbb")} {
		if err := system.Remove(context.Background(), held, proof, routes, io.Discard); err == nil {
			t.Errorf("%s: the removal passed", name)
		}
	}
	if asked, err := os.ReadFile(calls); err == nil {
		t.Errorf("podman was called:\n%s", asked)
	}
	// and the right one does ask it, so the check above can fail
	if err := system.Remove(context.Background(), held, change.Asked(held.ID), routes, io.Discard); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(calls); err != nil {
		t.Error("a removal with its proof asked podman nothing")
	}
}

// podman's DNS file goes with the network that crate drops, and only then: one of a network that is there is another's.
func TestADNSFileGoesWithItsNetworkAlone(t *testing.T) {
	for name, c := range map[string]struct {
		exists string // what podman says of a network of the name, once the change's own is dropped
		goes   bool
	}{"no network has the name": {"exit 1", true}, "another network has it": {"exit 0", false}, "podman does not say": {"exit 125", false}} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			files := filepath.Join(dir, "networks", "aardvark-dns")
			script := `#!/bin/sh
case "$*" in
"network exists opcnone") ` + c.exists + ` ;;
"network ls"*) echo '[{"name": "opcnone", "id": "1", "labels": {"crate.id": "aaaaaaaaaaaaaaaa", "crate.name": "opcnone"}}]' ;;
"info"*) echo ` + dir + ` ;;
*json) echo '[]' ;;
esac
`
			err := errors.Join(os.MkdirAll(files, 0o755), os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755),
				os.WriteFile(filepath.Join(files, "opcnone"), nil, 0o644), os.WriteFile(filepath.Join(files, "opcnone-2"), nil, 0o644))
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("XDG_STATE_HOME", dir)
			t.Setenv("CRATE_SLICE", "opcnone")
			t.Setenv("WORKSPACE_ROUTER", "opcnone-router")
			t.Setenv("WORKSPACE_ROUTER_STATE", dir)
			held, err := change.Hold(context.Background(), "aaaaaaaaaaaaaaaa", "opcnone", true)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Release()
			_ = system.Remove(context.Background(), held, change.Asked(held.ID), noRouter{}, io.Discard)
			if _, err := os.Stat(filepath.Join(files, "opcnone")); os.IsNotExist(err) != c.goes {
				t.Errorf("expected the file to go %v, got %v", c.goes, err)
			}
			if _, err := os.Stat(filepath.Join(files, "opcnone-2")); err != nil {
				t.Errorf("the file of another network: %v", err)
			}
		})
	}
}

type noRouter struct{}

func (noRouter) Add(string, string, []router.Route) error { return nil }
func (noRouter) Remove(string, string) error              { return nil }
func (noRouter) Within() (string, error)                  { return "", nil }
