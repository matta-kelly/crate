package system_test

// An app from its definition (its [[apps]] folder) on real podman: the dev server from the checkout in a person's
// workspace, behind the router; the built image in a check, as the definition says production runs it; and a deploy
// that lacks a key the definition names.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/system"
)

// definition is an app.yaml of one Pod: an init container that refuses to end well without the values' greeting, then
// the app, which serves the greeting, the secret's word, and the same word as a file of the secret's volume on 8080,
// with a livenessProbe. Each image is the one the
// repo ships.
const definition = `apiVersion: v1
kind: Pod
metadata:
  name: hello
spec:
  initContainers:
    - name: prepare
      image: example.test/hello:VERSION
      command: ["sh", "-c", "test \"$GREETING\" = hello"]
      env:
        - { name: GREETING, valueFrom: { configMapKeyRef: { name: hello, key: GREETING } } }
  containers:
    - name: web
      image: example.test/hello:VERSION
      command: ["sh", "-c", "mkdir -p /tmp/www && echo \"$GREETING $WORD $(cat /run/hello/word)\" >/tmp/www/index.html && exec httpd -f -p 8080 -h /tmp/www"]
      ports:
        - { name: web, containerPort: 8080 }
      env:
        - { name: GREETING, valueFrom: { configMapKeyRef: { name: hello, key: GREETING } } }
        - { name: WORD, valueFrom: { secretKeyRef: { name: hello, key: WORD } } }
      livenessProbe:
        exec: { command: ["wget", "-qO-", "http://127.0.0.1:8080/"] }
      securityContext:
        readOnlyRootFilesystem: true
        allowPrivilegeEscalation: false
        capabilities: { drop: [ALL] }
      volumeMounts:
        - { name: word, mountPath: /run/hello, readOnly: true }
  volumes:
    - name: word
      secret:
        secretName: hello
        items:
          - { key: WORD, path: word }
`

const devValues = `apiVersion: v1
kind: ConfigMap
metadata:
  name: hello
data:
  GREETING: hello
---
apiVersion: v1
kind: Secret
metadata:
  name: hello
stringData:
  WORD: secret-word
`

func definedFiles(values string) map[string]string {
	return map[string]string{
		"deploy/app.yaml":   definition,
		"deploy/dev.yaml":   values,
		"deploy/prod.yaml":  "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: hello\ndata:\n  GREETING: prod\n",
		"app.Containerfile": "FROM " + busyboxImage + "\nUSER 1000:1000\n",
	}
}

// hello is the [[apps]] of the definition: hello, in deploy, built from app.Containerfile, with command its dev server.
func hello(command string) string {
	table := "[[apps]]\nname = \"hello\"\nfolder = \"deploy\"\nbuild = \"app.Containerfile\"\n"
	if command != "" {
		table += "command = " + fmt.Sprintf("%q", command) + "\n"
	}
	return table
}

func TestACheckRunsTheDefinitionWithTheBuiltImage(t *testing.T) {
	t.Parallel()
	w := newWorld(t, worldOpts{Kind: system.Check, Busybox: true, Apps: hello(""), AppFiles: definedFiles(devValues), Built: []string{"hello"}})
	w.up()

	if got := strings.Fields(w.mustRun("wget", "-qO-", "http://hello:8080/")); strings.Join(got, " ") != "hello secret-word secret-word" {
		t.Errorf("the tools member asks hello: expected the values' greeting, then the secret's word as a value and as a file, got %q", got)
	}
	if got := strings.ReplaceAll(strings.TrimSpace(w.mustRun("sh", "-c", `echo "$CRATE_APP_URL_HELLO"`)), "\r", ""); got != "http://"+w.name+"-hello:8080" {
		t.Errorf("CRATE_APP_URL_HELLO: expected the app's name and its first port, got %q", got)
	}
	app := w.name + "-hello-web"
	if got := w.podmanOK("inspect", "-f", "{{.Config.Image}}", app); got != "localhost/"+w.name+"-hello:latest" {
		t.Errorf("the app's image: expected the check's build, got %s", got)
	}
	rows := []struct{ what, format, want string }{
		{"the root", "{{.HostConfig.ReadonlyRootfs}}", "true"},
		{"the capabilities", "{{.EffectiveCaps}}", "[]"},
	}
	for _, row := range rows {
		if got := w.podmanOK("inspect", "-f", row.format, app); got != row.want {
			t.Errorf("%s, as the definition says: expected %s, got %s", row.what, row.want, got)
		}
	}
	if got := w.podmanOK("secret", "ls", "--format", "{{.Name}}", "--filter", "name="+w.name+"-hello-hello"); got != w.name+"-hello-hello" {
		t.Errorf("the play's secret: expected it named for the system and the app, %s-hello-hello, got %q", w.name, got)
	}

	if err := w.sys.Remove(nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	w.mustLeaveNothing()
}

func TestAWorkspaceRunsTheDefinitionWithItsDevServerBehindTheRouter(t *testing.T) {
	t.Parallel()
	r, p := ownRouter(t)
	w := newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Router: r,
		Apps:     hello(`mkdir -p /tmp/www && echo "$GREETING $WORD dev-server from $(pwd)" >/tmp/www/index.html && exec httpd -f -p 8080 -h /tmp/www`),
		AppFiles: definedFiles(devValues)})
	w.up()

	want := "hello secret-word dev-server from " + w.root
	if got := strings.TrimSpace(w.mustRun("wget", "-qO-", "http://hello:8080/")); got != want {
		t.Errorf("the tools member asks hello: expected %q, got %q", want, got)
	}
	through(t, p, w.name+".localhost", want)
	through(t, p, "web."+w.name+".localhost", want)
	if got := w.podmanOK("inspect", "-f", "{{.Config.User}}", w.name+"-hello-web"); got != "0:0" {
		t.Errorf("the dev server's user: expected the tools member's, 0:0, got %s", got)
	}
	if got := w.podmanOK("inspect", "-f", "{{.EffectiveCaps}}", w.name+"-hello-web"); got != "[CAP_DAC_OVERRIDE CAP_FOWNER CAP_SETFCAP]" {
		t.Errorf("the dev server's capabilities: expected the tools member's three and no other, got %s", got)
	}
	if got := w.podmanOK("inspect", "-f", "{{.HostConfig.SecurityOpt}}", w.name+"-hello-web"); !strings.Contains(got, "no-new-privileges") {
		t.Errorf("the dev server's security options: expected no-new-privileges, got %s", got)
	}

	// podman puts no cgroup of its own on the dev server, so the limits are the scope's: read from the container's own
	// cgroup, as the kernel keeps it
	pid := strings.TrimSpace(w.podmanOK("inspect", "-f", "{{.State.Pid}}", w.name+"-hello-web"))
	cg, err := os.ReadFile("/proc/" + pid + "/cgroup")
	if err != nil {
		t.Fatalf("the dev server's cgroup: %v", err)
	}
	dir := "/sys/fs/cgroup" + strings.TrimPrefix(strings.TrimSpace(string(cg)), "0::")
	for file, want := range map[string]string{"pids.max": "2048", "memory.swap.max": "0"} {
		if got, err := os.ReadFile(dir + "/" + file); err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("the dev server's %s: expected %s, got %q, %v", file, want, got, err)
		}
	}
	if got, err := os.ReadFile(dir + "/memory.max"); err != nil || strings.TrimSpace(string(got)) == "max" {
		t.Errorf("the dev server's memory.max: expected a limit, got %q, %v", got, err)
	}

	w.up() // a second up changes nothing
	if err := w.sys.Remove(nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	w.mustLeaveNothing()
	if _, err := r.URLs(w.name); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after down: expected no routes, got %v", err)
	}
}

func TestADeployThatLacksAKeyTheDefinitionNamesFailsUpAndNamesIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t, worldOpts{Kind: system.Check, Busybox: true, Apps: hello(""), Built: []string{"hello"},
		AppFiles: definedFiles(strings.Replace(devValues, "WORD: secret-word", "OTHER: x", 1))})
	if err := w.sys.Hold(); err != nil {
		t.Fatalf("Hold: %v", err)
	}
	if err := w.sys.Image(context.Background()); err != nil {
		t.Fatalf("Image: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := w.sys.Up(ctx)
	if err == nil || !strings.Contains(err.Error(), "WORD") {
		t.Fatalf("Up with a Secret that lacks WORD: expected an error that names WORD, got %v", err)
	}
	w.mustLeaveNothing()
}

// A check that prints a Secret crate mounted into an app (here the app serves it, and the check asks the app) leaves it
// out of the run's output file and out of the reason: the Secrets crate renders for a system are held as secrets for
// the run, read from the repo's own dev.yaml where crate reads them to mount them, and let go when the system is down (the secrets package tests that).
func TestACheckThatPrintsAMountedSecretIsMaskedInTheRunsOutputAndItsReason(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "log.jsonl")
	rec := record.Start(log, nil, record.Line{Layer: record.LayerCheck, Repo: "r", Commit: strings.Repeat("a", 40)})
	w := newWorld(t, worldOpts{Kind: system.Check, Busybox: true, Apps: hello(""), AppFiles: definedFiles(devValues), Built: []string{"hello"}})
	w.up()
	out := rec.Output(filepath.Join(dir, "output"))
	code, err := w.sys.Run(context.Background(), []string{"wget", "-qO-", "http://hello:8080/"}, nil, nil, out, out)
	if err != nil || code != 0 {
		t.Fatalf("the check: expected exit 0, got %d, %v", code, err)
	}
	rec.End(record.Error, record.Detail{Reason: "the check printed: secret-word secret-word"})

	files, _ := filepath.Glob(filepath.Join(dir, "output", "*.log"))
	if len(files) != 1 {
		t.Fatalf("expected one output file, got %v", files)
	}
	for _, file := range append(files, log) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "secret-word") {
			t.Errorf("%s: expected the mounted Secret's value masked, got\n%s", file, data)
		}
	}
	if data, _ := os.ReadFile(files[0]); !strings.Contains(string(data), "hello ***") {
		t.Errorf("expected the greeting kept and the Secret masked (hello *** ***), got %q", data)
	}
	if err := w.sys.Remove(nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}
