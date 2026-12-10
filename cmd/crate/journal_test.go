package main

import (
	"os"
	"testing"

	"github.com/matta-kelly/crate/internal/record"
)

// TestAServerVerbWritesTheJournalAndATestRunDoesNot covers both ends of the choice: with CRATE_JOURNAL unset, as on
// the server, each server verb sends its record to the journal and a person's verb does not; and this package's
// own run has CRATE_JOURNAL=off (TestMain), so no verb it starts writes the real journal.
func TestAServerVerbWritesTheJournalAndATestRunDoesNot(t *testing.T) {
	if got := os.Getenv(record.JournalEnv); got != "off" {
		t.Fatalf("a test run must have %s=off, has %q", record.JournalEnv, got)
	}
	for verb := range server {
		if journalOn(verb) {
			t.Errorf("%s: a test run would write the journal", verb)
		}
	}
	t.Setenv(record.JournalEnv, "")
	for verb := range server {
		if !journalOn(verb) {
			t.Errorf("%s: a server verb must write the journal", verb)
		}
	}
	if journalOn("up") {
		t.Errorf("up: a person's verb must stay out of the journal")
	}
}
