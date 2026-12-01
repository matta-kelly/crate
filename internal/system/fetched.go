package system

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/fetch"
	"github.com/matta-kelly/crate/internal/ship"
)

// [tools] fetch: what the repo's check reads from a private registry, fetched before it runs, outside the tools member,
// with the account's own registry login. The member reads the fetched layout read-only at fetch.Path, which
// CRATE_FETCHED names, and never sees the login.

// fetchedDir is the system's fetched layout on the host: $XDG_STATE_HOME/crate/fetched/<system>, ~/.local/state when it
// is unset. It goes with the system.
func (s *System) fetchedDir() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "crate", "fetched", s.spec.Name)
}

// Fetch runs [tools] fetch in the tools member, from the checkout, with no login, and fetches each item it prints into
// the system's layout, with the account's login. A repo with no [tools] fetch fetches nothing.
func (s *System) Fetch(ctx context.Context, out io.Writer) error {
	decl, _, err := s.read()
	if err != nil {
		return err
	}
	if decl.Tools.Fetch == "" {
		return nil
	}
	var list bytes.Buffer
	code, err := s.Run(ctx, []string{"sh", "-c", "cd " + shellQuote(s.spec.Checkout) + " && " + decl.Tools.Fetch}, nil, nil, &list, out)
	if err != nil {
		return err
	}
	if code != 0 {
		return fault.Change(fmt.Errorf("[tools] fetch, %q, exited %d", decl.Tools.Fetch, code))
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
	f := fetch.Fetcher{Layout: s.fetchedDir(), Login: login, Plain: ship.Plain}
	if err := f.Fetch(ctx, items); err != nil {
		return fmt.Errorf("[tools] fetch: %w", err)
	}
	fmt.Fprintf(out, "crate: fetched %d for the check, into CRATE_FETCHED\n", len(items))
	return nil
}
