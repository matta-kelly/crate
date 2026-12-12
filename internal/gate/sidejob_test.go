package gate

// The pusher's message: a job beside the worker that did not start is told as that, and the land goes on. It is not
// the land's failure, and the job's own record stays an error.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/devimage"
)

func TestASideJobThatDoesNotStartIsNotAFailedLand(t *testing.T) {
	f := newFixture(t, "name = \"repo\"\nimage = \"dev\"\n\n[dev]\nimage = \"localhost:5000/o/repo-dev\"\ninputs = [\".crate/Containerfile\"]\n")
	if err := os.MkdirAll(filepath.Join(f.client, ".crate"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(".crate/Containerfile", "FROM scratch\n")
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", "the dev image")
	f.git(f.client, "push", "-q", f.repo.Bare, "main")
	image, hash, err := devimage.Of(devimage.Options{Root: f.repo.Bare, Rev: f.repo.main()})
	if err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(os.Getenv("XDG_STATE_HOME"), "crate", "dev-images")
	if err := os.MkdirAll(filepath.Dir(ledger), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledger, []byte(image+":"+hash+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	stub := "#!/bin/sh\necho 'Error: cannot open the store' >&2\nexit 125\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// a push whose queue ref is deleted touches the queue and starts the worker: none has work, the cache cannot ask
	var out bytes.Buffer
	updates := []Update{{Ref: queueRef(strings.Repeat("a", 40)), New: strings.Repeat("0", 40)}}
	landed, err := f.repo.Received(updates, false, &out)
	if err != nil || !landed {
		t.Fatalf("a side job that did not start: expected the land to go on, got %v, %v", landed, err)
	}
	for _, want := range []string{"not a failed land", "dev image cache did not start", "podman image exists", "the land goes on"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the pusher's message: expected it to say %q, got %q", want, out.String())
		}
	}
	// the cache's own record stays an error
	data, err := os.ReadFile(f.repo.state("log.jsonl"))
	if err != nil || !strings.Contains(string(data), `"verdict":"error"`) {
		t.Errorf("the record: expected a verdict error of the cache, got %q, %v", data, err)
	}
}

func TestOnlyTheWorkersOwnFailureFailsAPusher(t *testing.T) {
	side := &SideJobError{Err: os.ErrInvalid}
	if s, rest := SplitSideJobs(side); s == nil || rest != nil {
		t.Errorf("a side job alone: expected a side error and no rest, got %v and %v", s, rest)
	}
	own := os.ErrPermission
	if s, rest := SplitSideJobs(joinErrors(own, side)); s == nil || rest == nil || rest.Error() != own.Error() {
		t.Errorf("the worker's failure beside a side job: expected both apart, got %v and %v", s, rest)
	}
}

func joinErrors(errs ...error) error { return errors.Join(errs...) }
