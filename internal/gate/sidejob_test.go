package gate

// The pusher's message: a job beside the worker that did not start is told as that, and the land goes on. It is not
// the land's failure, and the job's own record stays an error.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// Each of the five jobs with work that cannot start says so by its own name, in this order, and holds up neither the
// others nor the worker. One whose run holds its lock is under way: it is not started again, and is no failure.
func TestEachSideJobSaysThatItDidNotStart(t *testing.T) {
	f := newFixture(t, `name = "repo"
image = "dev"
ship = "npm"

[dev]
image = "localhost:5000/o/repo-dev"
inputs = ["file"]
containerfile = "file"

[[apps]]
name = "web"
folder = "web"
publish = "localhost:5000/o/web"
inputs = ["file"]

[[images]]
publish = "localhost:5000/o/img"
containerfile = "file"
inputs = ["file"]

[[artifacts]]
publish = "localhost:5000/o/tool"
containerfile = "file"
`)
	if err := os.Mkdir(filepath.Join(f.client, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write("web/Containerfile", "FROM scratch\n")
	f.git(f.client, "add", "-A")
	f.git(f.client, "commit", "-qm", "the app")
	f.git(f.client, "push", "-q", f.repo.Bare, "main")
	f.git(f.repo.Bare, "remote", "add", "github", f.client)
	f.git(f.repo.Bare, "tag", "v0.1.0", "main")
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
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte("#!/bin/sh\n[ \"$2\" != inspect ] || echo "+f.repo.main()+"\n"), 0o755); err != nil { // it holds every image, and each is of main
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	jobs := []struct{ name, says string }{{"ship", "the publish"}, {"cache", "the dev image cache"},
		{"images", "the images' publish"}, {"artifacts", "the artifacts' publish"}, {"npm", "the npm release"}}
	var want []string
	for _, job := range jobs { // a file where the job's folder goes
		if err := os.MkdirAll(f.repo.state(), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.repo.state(job.name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		want = append(want, job.says+" did not start: mkdir "+f.repo.state(job.name)+": not a directory")
	}
	state, side, err := f.repo.StartWorker()
	if state != WorkerIdle || err != nil || side == nil || side.Error() != strings.Join(want, "\n") {
		t.Errorf("expected an idle worker and\n%s\ngot %s, and\n%v\nand %v", strings.Join(want, "\n"), state, side, err)
	}

	for _, job := range jobs {
		if err := os.Remove(f.repo.state(job.name)); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(f.repo.state(job.name), 0o755); err != nil {
			t.Fatal(err)
		}
		unlock, err := f.repo.lock(job.name + "/" + job.name + ".lock")
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
	}
	if _, side, err := f.repo.StartWorker(); side != nil || err != nil {
		t.Errorf("jobs under way: expected no error, got %v and %v", side, err)
	}
	for _, job := range jobs {
		if _, err := os.Stat(f.repo.state(job.name, "run.log")); err == nil {
			t.Errorf("%s: expected no second run beside the one that holds its lock", job.name)
		}
	}
}

// Who waits for a land starts the worker when none runs, and no publish: one that fails would be tried every five seconds.
func TestAWaitForALandTriesNoPublish(t *testing.T) {
	f, _ := busyShipFixture(t)
	asked := filepath.Join(t.TempDir(), "asked")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte("#!/bin/sh\necho \"$*\" >>"+asked+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	sha := f.change("a", map[string]string{"a": "a\n"})
	unlock, err := f.repo.lock("worker.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	go func() {
		time.Sleep(6 * time.Second)
		appendTo(f.repo.entryLog(sha), notLandedPrefix+"the test ends it")
	}()
	if _, err := f.repo.Wait(sha, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if calls, err := os.ReadFile(asked); err == nil {
		t.Errorf("expected the wait to look for no publish, got\n%s", calls)
	}
}
