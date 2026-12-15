package gate

// The dev image cache's record: a store that crate cannot ask is the machine's failure, an error of the cache and never
// a verdict on a change.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/record"
)

func TestACacheThatCannotAskTheStoreIsAnErrorOfTheCache(t *testing.T) {
	f := newFixture(t, "name = \"repo\"\nimage = \"dev\"\n\n[dev]\nimage = \"localhost:5000/o/repo-dev\"\ninputs = [\".crate/Containerfile\"]\n")
	if err := os.MkdirAll(filepath.Join(f.client, ".crate"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(".crate/Containerfile", "FROM scratch\n")
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", "the dev image")
	f.git(f.client, "push", "-q", f.repo.Bare, "main")

	// the ledger holds the image of main, and podman cannot answer for it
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

	if _, _, _, err := f.repo.cacheWork(context.Background()); err == nil {
		t.Fatal("expected the cache's work to fail")
	}
	data, err := os.ReadFile(f.repo.state("log.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var steps []record.Line
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var line record.Line
		if err := json.Unmarshal([]byte(l), &line); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, line)
	}
	if len(steps) != 2 || steps[0].Step != record.Held || steps[0].Verdict != record.Error ||
		steps[1].Step != record.Total || steps[1].Verdict != record.Error || steps[1].Layer != record.LayerCache ||
		steps[1].FailedCheck != record.Held || !strings.Contains(steps[1].Reason, "podman image exists") ||
		!strings.Contains(steps[1].Reason, "cannot open the store") {
		t.Errorf("expected a held step and a total, both error, naming podman image exists, got %+v", steps)
	}
}

// A store that is busy (a stand-in podman that holds the lock, so an image exists never answers) is not a failure of the
// cache: the start asks once, starts nothing, and records nothing, and the next start asks again. A run of its own
// waits for the store, and its limit is the store's, never a record of a failed cache.
func TestACacheThatFindsTheStoreBusyStartsNothingAndRecordsNothing(t *testing.T) {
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
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte("#!/bin/sh\nexec sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CRATE_LIMIT_SCALE", "900") // every limit is 1 s

	if err := f.repo.StartCache(); err != nil {
		t.Errorf("expected the start to find the store busy and wait for the next start, got %v", err)
	}
	if _, err := os.Stat(f.repo.state("log.jsonl")); err == nil {
		data, _ := os.ReadFile(f.repo.state("log.jsonl"))
		t.Errorf("expected no record of a busy store, got\n%s", data)
	}
	if _, _, _, err := f.repo.cacheWork(process.Once(context.Background())); !errors.Is(err, process.ErrNotKnown) {
		t.Errorf("expected not known yet, got %v", err)
	}
}

// A value crate holds as a secret never reaches a change's log: not what a run streams into it (entryLogs), and not a
// line crate appends to it (appendTo).
func TestNoSecretReachesAChangesLog(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	secret := "registry-write-token-0123456789"
	if err := os.MkdirAll(filepath.Join(config, "crate"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "crate", "push-auth.json"), []byte(`{"auths":{"ghcr.io":{"password":"`+secret+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, "")
	sha := f.change("a change", map[string]string{"x": "1"})
	out, closeLogs := f.repo.entryLogs([]string{sha})
	_, _ = out.Write([]byte("check said " + secret[:10]))
	_, _ = out.Write([]byte(secret[10:] + "\n"))
	closeLogs()
	appendTo(f.repo.entryLog(sha), "crate: crate could not check it ("+secret+")")
	data, err := os.ReadFile(f.repo.entryLog(sha))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), secret) || strings.Count(string(data), "***") != 2 {
		t.Errorf("expected the secret masked in both, got\n%s", data)
	}
}
