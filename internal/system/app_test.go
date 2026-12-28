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

	"github.com/matta-kelly/crate/internal/machine/machinetest"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/router"
	"github.com/matta-kelly/crate/internal/system"
)

// serve is a busybox httpd on port that serves the word, which the shell expands.
func serve(word string, port int) string {
	return fmt.Sprintf("mkdir -p /tmp/www && echo %s >/tmp/www/index.html && trap 'exit 0' TERM && { httpd -f -p %d -h /tmp/www & wait; }", word, port)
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
		if app := w.podmanOK("pod", "inspect", pod, "--format", `{{index .Labels "crate.app"}}`); w.name+"-"+app != pod { // by it a dev server goes at once
			t.Errorf("the pod %s has the label of the app %q", pod, app)
		}
	}
	through(t, p, w.name+".localhost", "site-word")
	through(t, p, "web."+w.name+".localhost", "site-word")
	through(t, p, "api."+w.name+".localhost", "api-word")

	// an app that the folder no longer asks for goes, with its secret and its route
	toml, _ := os.ReadFile(filepath.Join(w.root, "crate.toml"))
	first, _, _ := strings.Cut(string(toml), "[[apps]]\nname = \"api\"")
	w.write("crate.toml", first)
	w.up()
	through(t, p, "web."+w.name+".localhost", "site-word")
	if urls, _ := r.URLs(w.name); len(urls) != 2 {
		t.Errorf("without its api: expected the site's two URLs, got %v", urls)
	}
	if left := strings.Join(w.leftovers(), " "); strings.Contains(left, w.name+"-api") || strings.Contains(left, w.name+".api") || !strings.Contains(left, w.name+".site.keys") {
		t.Errorf("without its api: expected its pod and its secret gone and the site's there, got %s", left)
	}
	first, _, _ = strings.Cut(first, "[[apps]]")
	w.write("crate.toml", first)
	w.up()
	if urls, err := r.URLs(w.name); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("without an app: expected no routes, got %v %v", urls, err)
	}
	w.down()
}

// A check builds the apps it names, and plays one whose image is there already from that: no build of it, and it stays.
func TestACheckBuildsAnAppOrPlaysTheImageThatIsThere(t *testing.T) {
	t.Parallel()
	tables, files := twoApps()
	kept := "localhost/crate-kept-" + strings.ToLower(t.Name()) + ":abc"
	w := newWorld(t, worldOpts{Kind: system.Check, Busybox: true, Apps: tables, AppFiles: files, Built: []string{"site", "api"},
		Kept: map[string]string{"site": kept}})
	w.podmanOK("tag", busyboxImage, kept)
	t.Cleanup(func() { _, _ = w.podman("image", "rm", kept) })
	w.up()

	if got := strings.TrimSpace(w.mustRun("sh", "-c", `wget -qO- "$CRATE_APP_URL_API/"; wget -qO- "$CRATE_APP_URL_SITE/"`)); got != "api-word\nsite-word" {
		t.Errorf("expected both apps, got %q", got)
	}
	if got := w.podmanOK("inspect", "-f", "{{.Config.Image}}", w.name+"-api-web"); got != "localhost/"+w.name+"-api:latest" {
		t.Errorf("the api's image: expected the check's build, got %s", got)
	}
	if got := w.podmanOK("inspect", "-f", "{{.Config.Image}}", w.name+"-site-web"); got != kept {
		t.Errorf("the site's image: expected the one that is there, got %s", got)
	}
	if _, err := w.podman("image", "exists", w.name+"-site"); err == nil {
		t.Error("it built the site, whose image is there")
	}

	w.over()
	if _, err := w.podman("image", "exists", w.name+"-api"); err == nil {
		t.Errorf("after down: expected the image %s-api gone, it is there", w.name)
	}
	if _, err := w.podman("image", "exists", kept); err != nil {
		t.Errorf("after down: expected %s to stay, it is gone", kept)
	}
}

// Each port's name is its route's, so two apps that share one are refused before anything starts.
func TestTwoAppsThatShareAPortNameAreRefused(t *testing.T) {
	t.Parallel()
	site, files := app("site", "site", serve("site", 8080), "w", 8080, "web")
	api, apiFiles := app("api", "api", serve("api", 9090), "w", 9090, "web")
	maps.Copy(files, apiFiles)
	w := newWorld(t, worldOpts{Kind: system.Check, Busybox: true, Apps: site + api, AppFiles: files})
	if err := w.sys.Hold(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := w.sys.Image(context.Background()); err != nil {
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
	table, files := app("web", "deploy", "echo app-says-hello; trap 'exit 0' TERM; sleep 600 & wait", "w", 8080, "web")
	files["deploy/app.yaml"] = strings.Replace(files["deploy/app.yaml"], `["wget", "-qO-", "http://127.0.0.1:8080/"]`, `["false"]`, 1)
	w := newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Apps: table, AppFiles: files})
	began := time.Now()
	err := w.level(false)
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
	// a command is not held back by it, waits for it once at most, and up asks it again
	if err := w.level(true); err != nil {
		t.Errorf("a command beside an app that is not well: %v", err)
	}
	w.out.Reset()
	if err := w.level(true); err != nil || w.out.Len() > 0 {
		t.Errorf("a second command: expected no word of it, got %v %q", err, w.out.String())
	}
	if err := w.level(false); err == nil {
		t.Error("a second up passed")
	}
	w.down()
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
		w.down()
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
	w.up()
	if got := strings.TrimSpace(w.mustRun("wget", "-qO-", "http://web:8080/")); got != "second" {
		t.Errorf("the dev server after a second up -e: expected second, got %q", got)
	}
	// one who does not pass it changes nothing, and what is made again has it still
	os.Unsetenv("SECRET")
	w.pass = nil
	w.up()
	if got := strings.TrimSpace(w.mustRun("wget", "-qO-", "http://web:8080/")); got != "second" {
		t.Errorf("the dev server after an up with no -e: expected second, got %q", got)
	}
	w.write("deploy/dev.yaml", files["deploy/dev.yaml"]+"  MORE: more\n")
	w.up()
	if got := strings.TrimSpace(w.mustRun("wget", "-qO-", "http://web:8080/")); got != "second" {
		t.Errorf("the dev server that was made again: expected second, got %q", got)
	}
	w.down()
}

// crate up -e wins over the app's envFrom, whose other names stay, and over them the container's own env does not, as
// podman has it with no -e.
func TestANamePassedByNameWinsOverEnvFrom(t *testing.T) {
	t.Setenv("GREETING", "passed")
	files := definedFiles(devValues)
	own := `      env:
        - { name: GREETING, valueFrom: { configMapKeyRef: { name: hello, key: GREETING } } }
        - { name: WORD, valueFrom: { secretKeyRef: { name: hello, key: WORD } } }
      livenessProbe:`
	if strings.Count(files["deploy/app.yaml"], own) != 1 {
		t.Fatal("the definition: expected the app's env once")
	}
	files["deploy/app.yaml"] = strings.Replace(files["deploy/app.yaml"], own, `      env:
        - { name: WORD, value: own }
      envFrom:
        - configMapRef: { name: hello }
        - secretRef: { name: hello }
      livenessProbe:`, 1)
	ask := func(pass ...string) string {
		w := newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Pass: pass, Apps: hello(serve("$GREETING $WORD", 8080)), AppFiles: files})
		w.up()
		defer w.down()
		return strings.TrimSpace(w.mustRun("wget", "-qO-", "http://hello:8080/"))
	}
	if got := ask(); got != "hello secret-word" {
		t.Errorf("with no -e: expected both of envFrom's, got %q", got)
	}
	if got := ask("GREETING"); got != "passed secret-word" {
		t.Errorf("with -e GREETING: expected the passed one and envFrom's other, got %q", got)
	}
}

// A check records each step it takes, in order, on its run: one JSON line each, and an app's naming the app.
func TestACheckRecordsEachStepInOrder(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "log.jsonl")
	rec := record.Start(path, nil, record.Line{Layer: record.LayerCheck})
	table, files := app("web", "deploy", "", "up", 8080, "web")
	w := newWorld(t, worldOpts{Kind: system.Check, Busybox: true, Apps: table, AppFiles: files, Built: []string{"web"},
		Services: true, Setup: "true", Record: rec})
	w.up()
	rec.End(record.Pass, record.Detail{})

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
		steps = append(steps, line.Step+":"+line.Verdict)
		if (line.Step == record.Build || line.Step == record.App) && line.App != "web" {
			t.Errorf("the %s step: expected the app's name, got %q", line.Step, line.App)
		}
	}
	// a check fills its bases with setup before anything runs that a setup could put something in, and that goes with the check
	want := "hold:pass image:pass setup:pass services:pass tools:pass build:pass app:pass total:pass"
	if got := strings.Join(steps, " "); got != want {
		t.Errorf("expected the steps %q, got %q", want, got)
	}
	if err := w.sys.End(); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}
