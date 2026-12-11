package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/record"
)

// A release puts crate's own published line on the record: the layer release, the app crate, the version without a tag's
// v, the artifact with its digest, and the commit. A test keeps it out of the journal (CRATE_JOURNAL=off).
func TestAReleaseWritesCratesOwnPublishedLine(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv(record.JournalEnv, "off")
	commit, digest := strings.Repeat("a", 40), "sha256:"+strings.Repeat("b", 64)
	recordPublished(version{number: "8.1.2", tag: "v8.1.2", major: "v8"}, commit, digest)

	data, err := os.ReadFile(filepath.Join(state, "crate", "log.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var line record.Line
	if err := json.Unmarshal(data, &line); err != nil {
		t.Fatal(err)
	}
	if line.Layer != record.LayerRelease || line.Event != "published" || line.Source != "crate" || line.Repo != "crate" ||
		line.App != "crate" || line.Version != "8.1.2" || line.Commit != commit || line.Verdict != record.Pass ||
		line.Step != record.Total || line.Ref != Artifact+"@"+digest || line.Ts == "" {
		t.Errorf("expected crate's own published line, got %+v", line)
	}
	if record.Journal {
		t.Error("expected CRATE_JOURNAL=off to keep the line out of the journal")
	}
}
