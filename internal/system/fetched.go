package system

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/fetch"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/ship"
	"github.com/matta-kelly/crate/internal/state"
)

// [tools] fetch: what the repo's check reads from a private registry, fetched before it runs, outside the tools member,
// with the account's own registry login. The member reads the fetched layout read-only at fetch.Path, which
// CRATE_FETCHED names, and never sees the login.

// fetchedDir is a system's fetched layout on the host: $XDG_STATE_HOME/crate/fetched/<system>. It goes with the system.
func fetchedDir(system string) string {
	home, _ := state.Home()
	return filepath.Join(home, "crate", "fetched", system)
}

// keptDir is what the account's fetches keep for each other, beside the layouts: $XDG_STATE_HOME/crate/kept-fetched. No
// member mounts it.
func keptDir() string {
	home, _ := state.Home()
	return filepath.Join(home, "crate", "kept-fetched")
}

// Fetch runs [tools] fetch in the tools member, from the checkout, with no login, and fetches each item it prints into
// the system's layout, with the account's login. It is the step fetch. A repo with no [tools]
// fetch fetches nothing, and has no such step.
func (s *System) Fetch(ctx context.Context, out io.Writer) error {
	decl, _, err := s.read()
	if err != nil {
		return err
	}
	if decl.Tools.Fetch == "" {
		return nil
	}
	step := s.spec.Record.Step(record.Fetch)
	err = s.fetch(ctx, decl.Tools.Fetch, out)
	step.End(err)
	return err
}

func (s *System) fetch(ctx context.Context, command string, out io.Writer) error {
	var list bytes.Buffer
	code, err := s.Run(ctx, []string{"sh", "-c", "cd " + shellQuote(s.spec.Checkout) + " && " + command}, nil, nil, &list, out)
	if err != nil {
		return err
	}
	if code != 0 {
		return fault.Change(fmt.Errorf("[tools] fetch, %q, exited %d", command, code))
	}
	items, err := fetch.Parse(list.String())
	if err != nil {
		return fault.Change(err)
	}
	if len(items) == 0 {
		return nil
	}
	login, err := fetch.LoginFile()
	if err != nil {
		return fmt.Errorf("[tools] fetch: the registry login: %w", err)
	}
	f := fetch.Fetcher{Layout: fetchedDir(s.spec.Name), Kept: keptDir(), Login: login, Plain: ship.Plain}
	if err := f.Fetch(ctx, items); err != nil {
		return fmt.Errorf("[tools] fetch: %w", err)
	}
	fmt.Fprintf(out, "crate: fetched %d for the check, into CRATE_FETCHED\n", len(items))
	return nil
}
