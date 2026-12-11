package main

import (
	"strings"
	"testing"
)

// A change that did not land because crate could not check it (an error) is told so, and told to land again; a change
// the check rejected is told to fix it.
func TestNotLandedTextSaysWhoseFaultItIs(t *testing.T) {
	sha := "0123456789abcdef"
	errored := notLandedText(sha, "remote: crate: not landed: error: crate could not check it 3 times (podman image exists did not finish within 30s); land it again\n")
	if !strings.Contains(errored, "crate could not check it") || !strings.Contains(errored, "not at fault") ||
		!strings.Contains(errored, "Land it again") || strings.Contains(errored, "Fix it") {
		t.Errorf("expected crate's own failure to be said, got %q", errored)
	}
	fail := notLandedText(sha, "remote: crate: not landed: its check failed (the output above)\n")
	if !strings.Contains(fail, "did not land") || !strings.Contains(fail, "Fix it, commit, and land again") {
		t.Errorf("expected the change's failure to say fix it, got %q", fail)
	}
}
