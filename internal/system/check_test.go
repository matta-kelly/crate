package system_test

// The gate's case through the API, the seam to the machine, and the calls that fail.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/system"
)

// The queue's case: a check named as the queue names it, an extra read-only mount at its host path,
// and the volumes to keep. Remove keeps the named volume with what the setup wrote, and leaves no
// container, pod, network or service volume.
func TestTheGatesCaseThroughTheAPI(t *testing.T) {
	t.Parallel()
	mount := t.TempDir()
	if err := os.WriteFile(filepath.Join(mount, "note.txt"), []byte("from-mount\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("crate-test-%d-%d-check", os.Getpid(), serial.Add(1))
	keep := name + "-node-modules"
	w := newWorld(t, worldOpts{
		Kind:     system.Check,
		Name:     name,
		Setup:    "mkdir -p node_modules && echo written > node_modules/out",
		Services: true,
		Mounts:   []system.Mount{{Path: mount}},
	})
	w.up()

	if got := w.mustRun("cat", filepath.Join(mount, "note.txt")); strings.TrimSpace(got) != "from-mount" {
		t.Errorf("the extra mount: expected its file at the host's path, got %q", got)
	}
	if r := w.run("sh", "-c", "echo x > "+filepath.Join(mount, "other.txt")); r.err == nil && r.code == 0 {
		t.Errorf("the extra mount: expected it read-only, the write worked: %q", r.out)
	}

	if err := w.sys.End(); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if got := w.podmanOK("run", "--rm", "-v", keep+":/v", alpine, "cat", "/v/out"); strings.TrimSpace(got) != "written" {
		t.Errorf("the kept volume: expected what setup wrote, got %q", got)
	}
	for _, left := range w.leftovers() {
		if left == keep {
			continue
		}
		t.Errorf("after Remove: expected only %q, found %q", keep, left)
	}
}

// Up with a ctx that ends during setup says it ran past its limit, and Remove, by its own time, leaves nothing.
func TestUpPastItsLimitLeavesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t, worldOpts{
		Kind:     system.Check,
		Services: true,
		Setup:    "sleep 60",
	})
	if err := w.sys.Hold(context.Background()); err != nil {
		t.Fatalf("Hold: %v", err)
	}
	if err := w.sys.Image(context.Background()); err != nil {
		t.Fatalf("Image: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := w.sys.Up(ctx)
	if err == nil {
		t.Fatal("Up past its ctx: expected an error, got none")
	}
	if !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(strings.ToLower(err.Error()), "limit") {
		t.Errorf("Up past its ctx: expected it to say it ran past its limit, got %v", err)
	}
	if err := w.sys.End(); err != nil {
		t.Error(err)
	}
	w.mustLeaveNothing() // its setup did not end, so it has no base
}

// --- the failed ask ---

// podmanWrapper puts a podman first on PATH that fails one call with a message, and forwards every other
// call to the real podman.
func podmanWrapper(t *testing.T, fail string) {
	t.Helper()
	real, err := exec.LookPath("podman")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	guard := fmt.Sprintf("echo %q >&2; exit 125", "podman "+fail+" exploded")
	body := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n%s)\n  %s\n  ;;\nesac\nexec %q \"$@\"\n", fmt.Sprintf("%q*", fail), guard, real)
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A podman call that fails in Up makes Up fail with the step and podman's message, and leaves nothing of the
// system but the kept volumes.
func TestAFailedAskFailsUpAndLeavesNothing(t *testing.T) {
	for _, row := range []struct{ name, call, want string }{
		{"the network", "network create", "network create"},
		{"a kube play", "kube play", "kube play"},
		{"a run", "run", "run"},
		{"a volume", "volume create", "volume create"},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newWorld(t, worldOpts{Kind: system.Check, Services: true, Setup: "true"})
			podmanWrapper(t, row.call)
			if err := w.sys.Hold(context.Background()); err != nil {
				t.Fatalf("Hold: %v", err)
			}
			if err := w.sys.Image(context.Background()); err != nil {
				t.Fatalf("Image: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			err := w.sys.Up(ctx)
			if err == nil || !strings.Contains(err.Error(), "exploded") || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("Up with a failed %s: expected the step and podman's message %q, got %v", row.name, "podman "+row.call+" exploded", err)
			}
			w.over()
		})
	}
}

// A second Up of the same name after a kill leaves no member of the first, and keeps the volume the caller names: it
// holds what setup made, and nothing the first run wrote (check.go).
func TestASecondUpAfterAKillLeavesNoMemberOfTheFirst(t *testing.T) {
	t.Parallel()
	name := fmt.Sprintf("cratetest-%d-%d", os.Getpid(), serial.Add(1))
	keep := name + "-node-modules"
	w := newWorld(t, worldOpts{Kind: system.Check, Name: name, Services: true, Setup: "echo made > node_modules/setupmark"})
	w.up()
	w.mustRun("sh", "-c", "echo written > node_modules/runmark")
	old := w.podmanOK("inspect", w.name+"-tools", "--format", "{{.Id}}")
	w.podmanOK("kill", w.name+"-tools")

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := w.sys.Up(ctx); err != nil {
		t.Fatalf("Up after a kill: expected the system again, got %v", err)
	}
	if got := w.mustRun("cat", "node_modules/setupmark"); strings.TrimSpace(got) != "made" {
		t.Errorf("the kept volume: expected what setup made, got %q", got)
	}
	if r := w.run("test", "-e", "node_modules/runmark"); r.code == 0 {
		t.Errorf("the kept volume: expected nothing the first run wrote, found node_modules/runmark")
	}
	w.podmanOK("volume", "inspect", keep)
	if got := w.podmanOK("inspect", w.name+"-tools", "--format", "{{.Id}}"); got == old {
		t.Errorf("the tools member: expected a new one, still %s", old)
	}
	if got := w.podmanOK("inspect", w.name+"-tools", "--format", "{{.State.Running}}"); got != "true" {
		t.Errorf("the tools member: expected it running, got %q", got)
	}
	if _, err := w.podman("container", "exists", old); err == nil {
		t.Errorf("the first member %s: expected it gone", old)
	}
}

// A failed Image returns the call's error, in its place on the machine until Remove.
func TestAFailedImageReturnsItsCallErrorAndKeepsItsPlaceUntilRemove(t *testing.T) {
	w := newWorld(t, worldOpts{Kind: system.Check, NoDevImage: true, Setup: "true"})
	podmanWrapper(t, "build")
	if err := w.sys.Hold(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := w.sys.Image(context.Background())
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "build") || !strings.Contains(w.out.String(), "exploded") {
		t.Fatalf("Image with a failed build: expected the call's error and output, got %v and %q", err, w.out.String())
	}
	ops := func() (ops string) {
		for _, c := range w.rec.Calls {
			ops += c.Op + " "
		}
		return ops
	}
	if got := ops(); got != "Hold Place " {
		t.Errorf("the machine's calls: %s", got)
	}
	if err := w.sys.End(); err != nil {
		t.Fatal(err)
	}
	if got := ops(); got != "Hold Place Release " {
		t.Errorf("the machine's calls, after Remove: %s", got)
	}
}

// A new dev image's smoke is [tools] setup with no network, on the commit's tree: a setup that reaches out fails it and
// keeps no image; one that needs only the tree passes, and the image is kept.
func TestTheSmokeOfANewImageIsSetupWithNoNetwork(t *testing.T) {
	rows := []struct {
		name, setup string
		pass        bool
	}{
		{"a setup that needs the network", "wget -q -T 5 -O /dev/null http://example.com", false},
		{"a setup that needs only the tree", "test -f package-lock.json && test -f src/README.md", true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			w := newWorld(t, worldOpts{Kind: system.Check, NoDevImage: true, Setup: row.setup})
			hash, err := devimage.Hash(devimage.Options{Root: w.root})
			if err != nil {
				t.Fatal(err)
			}
			tag := w.devImage() + ":" + hash // [dev] image, the world's
			t.Cleanup(func() { _, _ = w.podman("image", "rm", tag) })
			if err := w.sys.Hold(context.Background()); err != nil {
				t.Fatalf("Hold: %v", err)
			}
			err = w.sys.Image(context.Background())
			if row.pass && err != nil {
				t.Fatalf("Image: expected the smoke to pass, got %v", err)
			}
			if !row.pass && (err == nil || !strings.Contains(err.Error(), "smoke")) {
				t.Fatalf("Image: expected the smoke to fail, got %v", err)
			}
			_, missing := w.podman("image", "exists", tag)
			if row.pass == (missing != nil) {
				t.Errorf("the tag %s: expected it kept only when the smoke passed (pass %v, exists err %v)", tag, row.pass, missing)
			}
			if _, err := w.podman("image", "exists", tag+"-candidate"); err == nil {
				t.Errorf("the candidate: expected it dropped")
			}
		})
	}
}

// A removal whose podman call fails gives an error that names what is left, and the next check of the name finishes it.
func TestARemovalThatFailsNamesWhatIsLeftAndTheNextCheckFinishes(t *testing.T) {
	w := newWorld(t, worldOpts{Kind: system.Check, Services: true})
	w.up()
	path := os.Getenv("PATH")
	podmanWrapper(t, "network rm")

	err := w.sys.End()
	if err == nil || !strings.Contains(err.Error(), w.name) {
		t.Fatalf("a down whose network rm fails: expected an error that names what is left (%q), got %v", w.name, err)
	}
	t.Setenv("PATH", path)
	w.up() // the next check of the name begins with it
	w.over()
}

// A check with no setup finds in its volumes what the check before it left there.
func TestTheVolumesOfACheckWithNoSetupAreKept(t *testing.T) {
	t.Parallel()
	w := newWorld(t, worldOpts{Kind: system.Check})
	w.up()
	w.mustRun("touch", "node_modules/mark")
	w.over()
	w.up()
	w.mustRun("test", "-e", "node_modules/mark")
	w.over()
}

// A check begins with nothing in its folder's name but the bases it wants, though the check before it ended well.
func TestACheckRemovesWhatCameAfterTheLastOneEnded(t *testing.T) {
	w := newWorld(t, worldOpts{Kind: system.Check})
	w.up()
	w.over()
	w.podmanOK("volume", "create", "--label=crate.folder="+w.root, "--label=crate.name="+w.name, w.name+"-stray")
	w.up()
	if _, err := w.podman("volume", "exists", w.name+"-stray"); err == nil {
		t.Error("the stray volume is there in the check")
	}
	w.over()
}

// warmRun is one check of a slot named name, on the world's system: up, the marks it reads, and Remove.
func warmRun(t *testing.T, w *world) (count int, leak bool) {
	t.Helper()
	w.up()
	count = strings.Count(w.mustRun("cat", "node_modules/count"), "x")
	leak = w.run("test", "-e", "node_modules/leak").code == 0
	w.mustRun("sh", "-c", "echo leak > node_modules/leak")
	if err := w.sys.End(); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	return count, leak
}

// setupSteps is how many setup steps the record at path holds.
func setupSteps(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var line record.Line
		if err := json.Unmarshal([]byte(l), &line); err != nil {
			t.Fatalf("not a JSON line: %q", l)
		}
		if line.Step == record.Setup {
			steps++
		}
	}
	return steps
}

// A check runs setup once per key: the first primes the kept volume, the next of the same key keeps it and runs no
// setup, and each starts from what setup made, with nothing an earlier check wrote. A new key primes again.
func TestACheckRunsSetupOncePerKey(t *testing.T) {
	t.Parallel()
	name := fmt.Sprintf("cratetest-%d-%d", os.Getpid(), serial.Add(1))
	path := filepath.Join(t.TempDir(), "log.jsonl")
	w := newWorld(t, worldOpts{Kind: system.Check, Name: name, Setup: "echo x >> node_modules/count",
		Record: record.Start(path, nil, record.Line{Layer: record.LayerCheck})})

	for i, want := range []struct {
		count int
		leak  bool
	}{{1, false}, {1, false}} {
		if count, leak := warmRun(t, w); count != want.count || leak != want.leak {
			t.Errorf("check %d: expected setup's mark %d time(s) and no leak, got %d and leak %v", i+1, want.count, count, leak)
		}
	}
	if got := setupSteps(t, path); got != 2 {
		t.Errorf("the setup steps: expected one for each of the two checks (primed, then kept), got %d", got)
	}

	toml := filepath.Join(w.root, "crate.toml")
	data, err := os.ReadFile(toml)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(toml, []byte(strings.Replace(string(data), "echo x >>", "echo xx >>", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if count, leak := warmRun(t, w); count != 2 || leak {
		t.Errorf("a new key: expected setup's new mark (two x) on a new base, and no leak, got %d and leak %v", count, leak)
	}
	if got := setupSteps(t, path); got != 3 {
		t.Errorf("the setup steps: expected a new key to prime again (a third step), got %d", got)
	}
}

// A setup that writes into the checkout cannot fill a base: the prime is refused once, and that key's setup runs in
// the tools member of each check, as before, and passes.
func TestASetupThatWritesTheCheckoutRunsInEachCheck(t *testing.T) {
	t.Parallel()
	name := fmt.Sprintf("cratetest-%d-%d", os.Getpid(), serial.Add(1))
	path := filepath.Join(t.TempDir(), "log.jsonl")
	w := newWorld(t, worldOpts{Kind: system.Check, Name: name, Setup: "echo x >> node_modules/count && touch built", Record: record.Start(path, nil, record.Line{Layer: record.LayerCheck})})
	warmRun(t, w)
	if _, err := os.Stat(filepath.Join(w.root, "built")); err != nil {
		t.Errorf("the checkout: expected setup's file, got %v", err)
	}
	if count, _ := warmRun(t, w); count != 2 {
		t.Errorf("the second check: expected setup to have run again (two marks), got %d", count)
	}
	if got := setupSteps(t, path); got != 3 {
		t.Errorf("the setup steps: expected a refused prime and setup in the tools member, then setup alone, got %d", got)
	}
}

// asked is a service that keeps what a setup sends it: a row by /cgi-bin/put, and what it has at /rows.
const asked = `apiVersion: v1
kind: Pod
metadata:
  name: WORKSPACE-postgres
spec:
  containers:
    - name: postgres
      image: docker.io/library/busybox:latest
      imagePullPolicy: IfNotPresent
      command: ["sh", "-c", "mkdir -p /tmp/cgi-bin; printf '#!/bin/sh\\necho; echo row >>/tmp/rows\\n' >/tmp/cgi-bin/put; chmod +x /tmp/cgi-bin/put; trap 'exit 0' TERM; httpd -f -p 5432 -h /tmp & wait"]
`

// A setup that puts something in a service has it there in each check: with no service near, it cannot fill a base, so it
// runs in each.
func TestASetupThatNeedsAServiceRunsInEachCheck(t *testing.T) {
	t.Parallel()
	w := newWorld(t, worldOpts{Kind: system.Check, Services: true,
		Setup: "for i in 1 2 3 4 5 6 7 8; do wget -T 2 -qO- http://postgres:5432/cgi-bin/put && echo x >>node_modules/count && exit; sleep 0.3; done; exit 1"})
	w.write(".crate/pod.yaml", asked)
	for i := range 3 {
		w.up()
		if got := strings.TrimSpace(w.mustRun("wget", "-T", "2", "-qO-", "http://postgres:5432/rows")); got != "row" {
			t.Errorf("check %d finds %q in the service", i+1, got)
		}
		w.over()
	}
}

// What a killed check left is ended by the next one that takes its place on the machine, of whatever repo, or its name: its
// members, its network and its database, but not its base. A person's workspace, a folder that is not a check's, and a check
// that lives lose nothing that way.
func TestWhatAKilledCheckLeftIsEndedByTheNext(t *testing.T) {
	t.Parallel()
	dead := newWorld(t, worldOpts{Kind: system.Check, Services: true, Setup: "echo x >> node_modules/count"})
	work := newWorld(t, worldOpts{Kind: system.Work, Services: true})
	next := newWorld(t, worldOpts{Kind: system.Check, Setup: "true"})
	hold := func(left string) {
		t.Helper()
		next.rec.Left = left
		if err := next.sys.Hold(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := next.sys.End(); err != nil {
			t.Fatal(err)
		}
	}
	dead.up()
	work.up()
	whole, its := len(dead.leftovers()), len(work.leftovers())
	hold(dead.root)
	hold(work.root)
	if len(dead.leftovers()) != whole || len(work.leftovers()) != its {
		t.Fatalf("a check that lives lost something: %q, %q", dead.leftovers(), work.leftovers())
	}
	dead.sys.Die()
	hold(dead.root)
	if left := dead.leftovers(); len(left) != 1 || left[0] != dead.name+"-node-modules" {
		t.Errorf("after the next check: %q, and expected the base alone", left)
	}
	if count, _ := warmRun(t, dead); count != 1 {
		t.Errorf("setup ran %d times: the base was not kept", count)
	}

	dead.up()
	dead.podmanOK("exec", dead.name+"-postgres-postgres", "touch", "/var/lib/postgresql/data/old")
	dead.sys.Die()
	dead.up()
	if out, err := dead.podman("exec", dead.name+"-postgres-postgres", "ls", "/var/lib/postgresql/data"); err != nil || out != "" {
		t.Errorf("the next check of the name has the database of the one before: %q, %v", out, err)
	}
}

// sharing is the [[apps]] table of an app that serves what the claim shared holds, under /data, and ok at /ok.
func sharing(name string) string {
	return fmt.Sprintf("[[apps]]\nname = %q\nfolder = %[1]q\n", name)
}

// sharingFiles are the definitions of the apps one and two, which both claim shared, and their builds.
func sharingFiles() map[string]string {
	files := map[string]string{}
	for _, name := range []string{"one", "two"} {
		files[name+"/app.yaml"] = `apiVersion: v1
kind: Pod
metadata:
  name: ` + name + `
spec:
  containers:
    - name: ` + name + `
      image: example.test/` + name + `:VERSION
      command: ["sh", "-c", "mkdir -p /www && ln -sfn /data /www/data && echo ok >/www/ok && trap 'exit 0' TERM && { httpd -f -p 8080 -h /www & wait; }"]
      ports: [{name: ` + name + `, containerPort: 8080}]
      livenessProbe: {exec: {command: ["wget", "-qO-", "http://127.0.0.1:8080/ok"]}}
      volumeMounts: [{name: data, mountPath: /data}]
  volumes: [{name: data, persistentVolumeClaim: {claimName: shared}}]
`
		files[name+"/dev.yaml"] = ""
		files[name+"/Containerfile"] = "FROM " + busyboxImage + "\n"
	}
	return files
}

// A check begins with its apps' claims empty, though the check before it wrote there: the claim is the check's own, and goes
// with it. Two apps of one system that name one claim share it, as two units of a node do. The account's own volume of the
// claim's name is never made.
func TestACheckBeginsWithEmptyClaimsThatItsAppsShare(t *testing.T) {
	t.Parallel()
	w := newWorld(t, worldOpts{Kind: system.Check, Busybox: true, Apps: sharing("one") + sharing("two"), AppFiles: sharingFiles(), Built: []string{"one", "two"}})
	for _, run := range []string{"first", "second"} {
		w.up()
		if got := strings.TrimSpace(w.mustRun("sh", "-c", "wget -qO- http://two:8080/data/mark 2>/dev/null || echo none")); got != "none" {
			t.Errorf("the %s check finds %q in its claim, which the check before it wrote", run, got)
		}
		w.podmanOK("exec", w.name+"-one-one", "sh", "-c", "echo "+run+" >/data/mark")
		if got := strings.TrimSpace(w.mustRun("sh", "-c", "wget -qO- http://two:8080/data/mark 2>/dev/null || echo none")); got != run {
			t.Errorf("the %s check: two finds %q of what one wrote to the claim they share", run, got)
		}
		if _, err := w.podman("volume", "exists", "shared"); err == nil {
			t.Errorf("the %s check made the account's own volume shared", run)
		}
		w.over()
	}
}
