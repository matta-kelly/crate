package record

import (
	"bytes"
	"os"
	"path/filepath"
)

// WriteSchema puts the embedded contract in a file on this machine, for a member to mount read-only, and gives its
// path: $XDG_STATE_HOME/crate/change-event.schema.json (~/.local/state when unset). The file is written beside itself
// and renamed onto its path, only when its bytes differ, so a member that mounts it never reads half of it, and one
// that holds the old file keeps it.
func WriteSchema() (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	path := filepath.Join(base, "crate", "change-event.schema.json")
	if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, Schema) {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "change-event.schema.json.*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(Schema); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return path, os.Rename(tmp.Name(), path)
}
