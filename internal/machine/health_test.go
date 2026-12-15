package machine

// The machine's health: errors in a row pause it at PauseAfter, and a pass sets it back.

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestErrorsInARowPauseTheMachineAndAPassResumesIt(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for i := 1; i < PauseAfter; i++ {
		h, err := Erred("podman did not answer")
		if err != nil || h.Paused != "" || h.Errors != i {
			t.Fatalf("error %d: expected a count of %d and no pause, got %+v, %v", i, i, h, err)
		}
	}
	h, err := Erred("podman images did not finish within 30s")
	if err != nil || h.Paused != "podman images did not finish within 30s" || h.Since.IsZero() {
		t.Fatalf("expected the %dth error to pause with its text, got %+v, %v", PauseAfter, h, err)
	}
	if h, _ := Erred("a later error"); h.Paused != "podman images did not finish within 30s" {
		t.Errorf("expected the pause to keep the error that made it, got %q", h.Paused)
	}
	if err := Passed(); err != nil {
		t.Fatal(err)
	}
	if h, err := ReadHealth(); err != nil || h.Errors != 0 || h.Paused != "" {
		t.Errorf("expected a pass to set the health back, got %+v, %v", h, err)
	}
}

func TestAPassBetweenErrorsStartsTheCountAgain(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for range PauseAfter - 1 {
		_, _ = Erred("x")
	}
	_ = Passed()
	if h, _ := Erred("x"); h.Errors != 1 || h.Paused != "" {
		t.Errorf("expected a count of 1 after a pass, got %+v", h)
	}
}

// The probe looks a name up in the image store and never lists it: `image exists` answers 1 for an image that is not
// there, and that is a store that answers. A listing waits for a prune or a build, so it would call a busy machine sick.
func TestProbeLooksUpAnImageAndNeverListsTheStore(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	stub := "#!/bin/sh\necho \"$*\" >>" + calls + "\n[ \"$1 $2\" = \"image exists\" ] && exit 1\n[ \"$1\" = images ] && exit 99\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := Probe(context.Background()); err != nil {
		t.Fatalf("expected a machine that answers, got %v", err)
	}
	data, _ := os.ReadFile(calls)
	if !strings.Contains(string(data), "image exists") || strings.Contains(string(data), "images") {
		t.Errorf("expected image exists and no listing, got\n%s", data)
	}
}

// A store that is busy has not answered yet, and a busy machine is a working one: the probe passes it, and a slot whose
// network cannot be asked about yet stays held, with no error said. The stand-in podman never answers image exists or
// network exists, as a podman that waits for the store's lock.
func TestABusyStoreIsNoSignThatTheMachineIsSick(t *testing.T) {
	dir := t.TempDir()
	stub := "#!/bin/sh\ncase \"$1 $2\" in \"image exists\"|\"network exists\") exec sleep 600;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CRATE_LIMIT_SCALE", "900") // an ask is 1 s
	if err := Probe(context.Background()); err != nil {
		t.Errorf("expected a busy store to pass the probe, got %v", err)
	}
	// the slot stays held, and nothing is said: the old code said "crate: ... the slot of busy stays held" of an error
	saved := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	free := (&ceiling{}).free(record{System: "busy", Bound: true})
	os.Stderr = saved
	_ = w.Close()
	said, _ := io.ReadAll(r)
	if free {
		t.Errorf("expected a slot whose network is not known yet to stay held")
	}
	if len(said) != 0 {
		t.Errorf("expected a busy store to be no error to say, got %q", said)
	}
}

// Only the image lookup counts a busy store as an answer: a podman that does not answer `info` in time is an error of the
// probe, so a machine whose podman is stuck stays paused.
func TestAProbeWhosePodmanDoesNotAnswerInfoIsAnError(t *testing.T) {
	dir := t.TempDir()
	stub := "#!/bin/sh\ncase \"$1\" in info) exec sleep 600;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CRATE_LIMIT_SCALE", "900")
	if err := Probe(context.Background()); err == nil {
		t.Errorf("expected an error from a podman that does not answer info")
	}
}
