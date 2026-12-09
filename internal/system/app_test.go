package system_test

// The apps on real podman: each app its own Pod, the dev server in a person's workspace behind the router, the built
// image in a check for the apps it names, and an app that never passes its health check.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/machine/machinetest"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

// serve is a busybox httpd on port that serves the word, which the shell expands.
func serve(word string, port int) string {
	return fmt.Sprintf("mkdir -p /tmp/www && echo %s >/tmp/www/index.html && exec httpd -f -p %d -h /tmp/www", word, port)
}

// app is one [[apps]] table, named name in folder, with command its dev server, and its folder's files: an app.yaml of
// one Pod whose container, web, serves $WORD on port, named portName, with a livenessProbe; a dev.yaml whose Secret,
// keys, gives WORD as word; and its Containerfile, busybox.
func app(name, folder, command, word string, port int, portName string) (string, map[string]string) {
	table := fmt.Sprintf("[[apps]]\nname = %q\nfolder = %q\n", name, folder)
	if command != "" {
		table += "command = " + strconv.Quote(command) + "\n"
	}
	definition := fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata:
  name: %[1]s
spec:
  containers:
    - name: web
      image: example.test/%[1]s:VERSION
      command: ["sh", "-c", %[2]q]
      ports:
        - { name: %[3]s, containerPort: %[4]d }
      env:
        - { name: WORD, valueFrom: { secretKeyRef: { name: keys, key: WORD } } }
      livenessProbe:
        exec: { command: ["wget", "-qO-", "http://127.0.0.1:%[4]d/"] }
`, name, serve("$WORD", port), portName, port)
	values := fmt.Sprintf("apiVersion: v1\nkind: Secret\nmetadata:\n  name: keys\nstringData:\n  WORD: %s\n", word)
	return table + "\n", map[string]string{
		folder + "/app.yaml":      definition,
		folder + "/dev.yaml":      values,
		folder + "/Containerfile": "FROM " + busyboxImage + "\nUSER 1000:1000\n",
	}
}

// twoApps is a site on web 8080 and an api on api 9090, each in its folder, each with a Secret named keys of its own.
func twoApps() (string, map[string]string) {
	site, siteFiles := app("site", "site", serve("$WORD", 8080), "site-word", 8080, "web")
	api, apiFiles := app("api", "api", serve("$WORD", 9090), "api-word", 9090, "api")
	files := maps.Clone(siteFiles)
	maps.Copy(files, apiFiles)
	return site + api, files
}

// ownRouter is a router of this test's own: its own name, port and state folder.
func ownRouter(t *testing.T) (*router.Router, int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	l.Close()
	name := fmt.Sprintf("cratetest-router-%d-%d", os.Getpid(), serial.Add(1))
	t.Cleanup(func() { _ = exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	return router.NewAt(&machinetest.Recorder{}, name, p, t.TempDir()), p
}

// through asks the router for host until it answers want, or 30 s pass.
func through(t *testing.T, p int, host, want string) {
	t.Helper()
	var last string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", p), nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			last = err.Error()
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		last = fmt.Sprintf("%d %s", resp.StatusCode, strings.TrimSpace(string(body)))
		if resp.StatusCode == 200 && strings.TrimSpace(string(body)) == want {
			return
		}
	}
	t.Fatalf("%s through the router: expected %q, got %s", host, want, last)
}

func TestAWorkspaceServesItsDevServerAtItsURLsAndDownLeavesNothing(t *testing.T) {
	t.Parallel()
	r, p := ownRouter(t)
	table, files := app("web", "deploy", serve("dev-server", 8080), "unused", 8080, "web")
	w := newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Router: r, Apps: table, AppFiles: files})
	w.up()

	if got := strings.TrimSpace(w.mustRun("wget", "-qO-", "http://web:8080/")); got != "dev-server" {
		t.Errorf("the tools member asks web: expected dev-server, got %q", got)
	}
	through(t, p, w.name+".localhost", "dev-server")
	through(t, p, "web."+w.name+".localhost", "dev-server")

	if err := w.sys.Remove(nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	w.mustLeaveNothing()
	if _, err := r.URLs(w.name); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after down: expected no routes, got %v", err)
	}
}

// A workspace runs each app's dev server as a Pod of its own: each by its name on the network and by its URL, each
// port a route and the first app's first port the workspace's own host, and each app's secrets its own, though two
// apps name a Secret alike.
func TestAWorkspaceRunsEachAppAsItsOwnPod(t *testing.T) {
	t.Parallel()
	r, p := ownRouter(t)
	tables, files := twoApps()
	w := newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Router: r, Apps: tables, AppFiles: files})
	w.up()

	for host, want := range map[string]string{"http://site:8080/": "site-word", "http://api:9090/": "api-word"} {
		if got := strings.TrimSpace(w.mustRun("wget", "-qO-", host)); got != want {
			t.Errorf("the tools member asks %s: expected its own app's secret, %s, got %q", host, want, got)
		}
	}
	want := fmt.Sprintf("http://%s-site:8080 http://%s-api:9090", w.name, w.name)
	if got := strings.TrimSpace(w.mustRun("sh", "-c", `echo "$CRATE_APP_URL_SITE" "$CRATE_APP_URL_API"`)); got != want {
		t.Errorf("CRATE_APP_URL_<APP>: expected each app's name and first port, %q, got %q", want, got)
	}
	for _, pod := range []string{w.name + "-site", w.name + "-api"} {
		if _, err := w.podman("pod", "exists", pod); err != nil {
			t.Errorf("each app its own Pod: expected %s", pod)
		}
	}
	through(t, p, w.name+".localhost", "site-word")
	through(t, p, "web."+w.name+".localhost", "site-word")
	through(t, p, "api."+w.name+".localhost", "api-word")

	if err := w.sys.Remove(nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	w.mustLeaveNothing()
}

// A check builds and plays only the apps it names: the others' Pods are never made.
func TestACheckBuildsAndPlaysOnlyTheAppsItNames(t *testing.T) {
	t.Parallel()
	tables, files := twoApps()
	w := newWorld(t, worldOpts{Kind: system.Check, Busybox: true, Apps: tables, AppFiles: files, Built: []string{"api"}})
	w.up()

	if got := strings.TrimSpace(w.mustRun("sh", "-c", `wget -qO- "$CRATE_APP_URL_API/"; echo "site:$CRATE_APP_URL_SITE"`)); got != "api-word\nsite:" {
		t.Errorf("the built api, and no site: expected api-word and no URL of the site, got %q", got)
	}
	if got := w.podmanOK("inspect", "-f", "{{.Config.Image}}", w.name+"-api-web"); got != "localhost/"+w.name+"-api:latest" {
		t.Errorf("the api's image: expected the check's build, got %s", got)
	}
	if _, err := w.podman("pod", "exists", w.name+"-site"); err == nil {
		t.Errorf("an app the check does not name: expected no Pod of it, found %s-site", w.name)
	}

	if err := w.sys.Remove(nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	w.mustLeaveNothing()
	if _, err := w.podman("image", "exists", w.name+"-api"); err == nil {
		t.Errorf("after down: expected the image %s-api gone, it is there", w.name)
	}
}

// Each port's name is its route's, so two apps that share one are refused before anything starts.
func TestTwoAppsThatShareAPortNameAreRefused(t *testing.T) {
	t.Parallel()
	site, files := app("site", "site", serve("site", 8080), "w", 8080, "web")
	api, apiFiles := app("api", "api", serve("api", 9090), "w", 9090, "web")
	maps.Copy(files, apiFiles)
	w := newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Apps: site + api, AppFiles: files})
	if err := w.sys.Hold(); err != nil {
		t.Fatal(err)
	}
	if err := w.sys.Image(); err != nil {
		t.Fatal(err)
	}
	err := w.sys.Up(context.Background())
	if err == nil || !strings.Contains(err.Error(), "site and api both have a port named web") {
		t.Fatalf("Up: expected an error that names both apps and the port, got %v", err)
	}
	w.mustLeaveNothing()
}

// The one test that shortens AppReady, so it runs alone: CRATE_LIMIT_SCALE is the process's.
func TestAnAppThatNeverPassesItsHealthFailsUpWithItsLog(t *testing.T) {
	t.Setenv("CRATE_LIMIT_SCALE", "6")
	table, files := app("web", "deploy", "echo app-says-hello; exec sleep 600", "w", 8080, "web")
	files["deploy/app.yaml"] = strings.Replace(files["deploy/app.yaml"], `["wget", "-qO-", "http://127.0.0.1:8080/"]`, `["false"]`, 1)
	w := newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Apps: table, AppFiles: files})
	if err := w.sys.Hold(); err != nil {
		t.Fatal(err)
	}
	if err := w.sys.Image(); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	err := w.sys.Up(context.Background())
	if err == nil {
		t.Fatalf("Up: expected an error, got none")
	}
	if took := time.Since(began); took > 2*time.Minute {
		t.Errorf("Up: expected it to stop at the ready limit, it took %s", took)
	}
	for _, word := range []string{"health", "app-says-hello"} {
		if !strings.Contains(err.Error(), word) {
			t.Errorf("Up's error: expected it to hold %q, got %v", word, err)
		}
	}
	w.mustLeaveNothing()
}

// Two person's workspaces on one router: each member has CRATE_ROUTER, and one workspace reaches the other's app through
// it by the other's host, though their networks keep them apart.
func TestAWorkspaceReachesAnothersAppThroughTheRouter(t *testing.T) {
	t.Parallel()
	r, _ := ownRouter(t)
	workspace := func(word string) *world {
		table, files := app("web", "deploy", serve(word, 8080), "w", 8080, "web")
		return newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Router: r, Apps: table, AppFiles: files})
	}
	glass := workspace("glass")
	landl := workspace("landl")
	glass.up()
	landl.up()

	within, err := r.Within()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(glass.mustRun("sh", "-c", `echo "$CRATE_ROUTER"`)); got != within {
		t.Errorf("the tools member's CRATE_ROUTER: expected %q, got %q", within, got)
	}
	if got := strings.TrimSpace(glass.podmanOK("exec", glass.name+"-web-web", "sh", "-c", `echo "$CRATE_ROUTER"`)); got != within {
		t.Errorf("the dev server's CRATE_ROUTER: expected %q, got %q", within, got)
	}
	ask := `wget -qO- --header "Host: ` + landl.name + `.localhost" "$CRATE_ROUTER/"`
	if got := strings.TrimSpace(glass.mustRun("sh", "-c", ask)); got != "landl" {
		t.Errorf("glass asks the router for landl's host: expected landl, got %q", got)
	}
	for _, w := range []*world{glass, landl} {
		if err := w.sys.Remove(nil); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		w.mustLeaveNothing()
	}
}

// crate up -e: the dev server takes a value from the host's env by its name, and a second up with -e makes it again,
// so it takes the name's new value.
func TestAWorkspacesDevServerTakesANamePassedByName(t *testing.T) {
	t.Setenv("SECRET", "first")
	table, files := app("web", "deploy", serve("$SECRET", 8080), "w", 8080, "web")
	w := newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Pass: []string{"SECRET"}, Apps: table, AppFiles: files})
	w.up()
	if got := strings.TrimSpace(w.mustRun("wget", "-qO-", "http://web:8080/")); got != "first" {
		t.Errorf("the dev server: expected the host's SECRET, first, got %q", got)
	}
	t.Setenv("SECRET", "second")
	if err := w.sys.Up(context.Background()); err != nil {
		t.Fatalf("the second Up: %v", err)
	}
	if got := strings.TrimSpace(w.mustRun("wget", "-qO-", "http://web:8080/")); got != "second" {
		t.Errorf("the dev server after a second up -e: expected second, got %q", got)
	}
	if err := w.sys.Remove(nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	w.mustLeaveNothing()
}

// A check records each step it takes, in order, on its run: one JSON line each, the image's saying where it came
// from, and an app's naming the app.
func TestACheckRecordsEachStepInOrder(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "log.jsonl")
	rec := record.Start(path, nil, record.Line{Kind: system.Check})
	table, files := app("web", "deploy", "", "up", 8080, "web")
	w := newWorld(t, worldOpts{Kind: system.Check, Busybox: true, Apps: table, AppFiles: files, Built: []string{"web"},
		Services: true, Setup: "true", Record: rec})
	w.up()
	rec.End(record.Pass, "")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var line record.Line
		if err := json.Unmarshal([]byte(l), &line); err != nil {
			t.Fatalf("not a JSON line: %q", l)
		}
		steps = append(steps, line.Step+":"+line.Result)
		if line.Step == record.Image && line.Note != string(devimage.Stored) {
			t.Errorf("the image step: expected the note %q, got %q", devimage.Stored, line.Note)
		}
		if (line.Step == record.Build || line.Step == record.App) && line.Note != "web" {
			t.Errorf("the %s step: expected the app's name as its note, got %q", line.Step, line.Note)
		}
	}
	// a check readies its kept volumes with setup before its tools member mounts them (warm.go)
	want := "hold:pass image:pass services:pass setup:pass tools:pass build:pass app:pass total:pass"
	if got := strings.Join(steps, " "); got != want {
		t.Errorf("expected the steps %q, got %q", want, got)
	}
	if err := w.sys.Remove(nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}
