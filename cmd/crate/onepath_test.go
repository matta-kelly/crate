package main_test

// The one path, by the nine cases it was designed for: what a person or an agent sees of a workspace, on real podman and
// real git. Each world is a throwaway repo with worktrees, whose names begin with opc and this run's number, and it ends
// what it made by crate's own down. A round is always for one change, at a time the test chooses.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	soon = time.Minute
	day  = 25 * time.Hour     // past the day after which a quiet change stops
	week = 8 * 24 * time.Hour // past the week after which one with no folder goes
)

// one is a repo with a server, a main clone and worktrees beside it.
type one struct {
	*ws
	image string
	env   []string
	path  string // the PATH crate runs with
}

// born is a service that keeps, in its volume, a word it made up at its first start, and serves it.
const born = `apiVersion: v1
kind: Pod
metadata:
  name: WORKSPACE-postgres
spec:
  containers:
    - name: postgres
      image: docker.io/library/busybox:latest
      imagePullPolicy: IfNotPresent # else each play asks the registry, which takes half a minute
      env: [{name: ROUND, value: "0"}]
      command: ["sh", "-c", "[ -s /data/born ] || cat /proc/sys/kernel/random/uuid > /data/born; trap 'exit 0' TERM; httpd -f -p 5432 -h /data & wait"]
      volumeMounts: [{name: WORKSPACE-pgdata, mountPath: /data}]
  volumes: [{name: WORKSPACE-pgdata, emptyDir: {}}]
`

func newOne(t *testing.T, files map[string]string) *one {
	t.Helper()
	dir := t.TempDir()
	w := &one{ws: &ws{t: t, dir: dir, root: filepath.Join(dir, "clone"), slice: testSliceName(),
		name: fmt.Sprintf("opc%dx%d", os.Getpid(), wsSerial.Add(1))}, image: "docker.io/library/busybox:latest", path: os.Getenv("PATH")}
	stopUserSlices(t, w.slice)
	all := map[string]string{
		"crate.toml": fmt.Sprintf("crate = \"5\"\nname = %q\nservices = \"pod.yaml\"\n[dev]\ninputs = [\"package-lock.json\"]\n"+
			"[tools]\nsetup = \"sh setup.sh\"\nvolumes = [\"node_modules\"]\n", w.name),
		"package-lock.json": "lock-1\n",
		"setup.sh":          "! grep bad package-lock.json && cp package-lock.json node_modules/lock && echo ran >> node_modules/setups && touch /made\n",
		"pod.yaml":          born,
		"code.txt":          "code-1\n",
		".gitignore":        "node_modules\n.env\nbuild\n",
	}
	for path, text := range files {
		all[path] = text
	}
	for path, text := range all {
		w.put("clone", path, text)
	}
	w.in(dir, "git", "init", "-q", "--bare", "server.git")
	w.in(w.root, "git", "init", "-q", "-b", "main")
	w.in(w.root, "git", "config", "user.name", "t")
	w.in(w.root, "git", "config", "user.email", "t@t")
	w.in(w.root, "git", "remote", "add", "server", filepath.Join(dir, "server.git"))
	w.commit("clone", "init")
	w.landed("clone")
	t.Cleanup(func() {
		w.path, w.env = os.Getenv("PATH"), nil
		for id := range w.all() {
			w.crate(dir, "down", "-id", id)
		}
		if left := w.all(); len(left) > 0 {
			t.Errorf("down leaves %v", left)
		}
	})
	return w
}

func (w *one) at(folder string) string { return filepath.Join(w.dir, folder) }

func (w *one) put(folder, path, text string) {
	w.t.Helper()
	path = filepath.Join(w.dir, folder, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

// in runs a program in a folder, and it must pass.
func (w *one) in(dir, prog string, args ...string) string {
	w.t.Helper()
	cmd := exec.Command(prog, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("%s %v: %v\n%s", prog, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *one) worktree(name string) string {
	w.in(w.root, "git", "worktree", "add", "-q", "-b", name, w.at(name))
	return w.at(name)
}

func (w *one) commit(folder, message string) string {
	w.in(w.at(folder), "git", "add", "-A")
	w.in(w.at(folder), "git", "commit", "-q", "-m", message)
	return w.in(w.at(folder), "git", "rev-parse", "HEAD")
}

// landed has the server say that the folder's commit landed, as its queue does.
func (w *one) landed(folder string) string {
	sha := w.in(w.at(folder), "git", "rev-parse", "HEAD")
	w.in(w.at(folder), "git", "push", "-q", "server", "HEAD:refs/landed/"+sha)
	return sha
}

func (w *one) command(dir string, args ...string) *exec.Cmd {
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.Command(self, args...)
	cmd.Dir = dir
	cmd.Env = append(filterEnv(os.Environ(), "PATH", "CONTAINER_HOST", "CRATE_LIMIT_SCALE"),
		"PATH="+w.path, "CRATE_ONE_PATH="+w.image, "CRATE_SLICE="+w.slice, "CRATE_JOURNAL=off", "CRATE_MACHINE="+w.at("no-machine.toml"),
		"XDG_STATE_HOME="+w.at("state"), "XDG_CONFIG_HOME="+w.at("config"), "CRATE_LOGS="+w.at("logs"), "CRATE_EVENTS="+w.at("events"),
		"WORKSPACE_ROUTER="+w.name+"-router", "WORKSPACE_ROUTER_PORT=1", "WORKSPACE_ROUTER_STATE="+w.at("router"))
	cmd.Env = append(cmd.Env, w.env...)
	return cmd
}

func (w *one) crate(dir string, args ...string) result {
	w.t.Helper()
	cmd := w.command(dir, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err := cmd.Run()
	if _, exited := err.(*exec.ExitError); err != nil && !exited {
		w.t.Fatal(err)
	}
	return result{code: cmd.ProcessState.ExitCode(), out: out.String(), err: errb.String(), took: time.Since(start)}
}

// ok is a crate that must pass, and gives what it printed.
func (w *one) ok(dir string, args ...string) string {
	w.t.Helper()
	r := w.crate(dir, args...)
	if r.code != 0 {
		w.t.Fatalf("crate %v in %s: exit %d\n%s%s", args, filepath.Base(dir), r.code, r.out, r.err)
	}
	return strings.TrimSpace(r.out)
}

// refused is a crate that must fail, and say why in these words.
func (w *one) refused(why, dir string, args ...string) {
	w.t.Helper()
	if r := w.crate(dir, args...); r.code == 0 || !strings.Contains(r.err, why) {
		w.t.Errorf("crate %v in %s: expected it refused for %q, got exit %d\n%s%s", args, filepath.Base(dir), why, r.code, r.out, r.err)
	}
}

// ask waits a few seconds, as up does not wait for a service to listen, and says what it answers.
const ask = "for i in $(seq 50); do wget -T 2 -qO- http://postgres:5432/born && exit; sleep 0.1; done; exit 1"

// word is what the workspace's service answers, by its name: the same word for as long as its data is the same.
func (w *one) word(dir string) string {
	w.t.Helper()
	word := w.ok(dir, "run", "sh", "-c", ask)
	if len(word) != 36 {
		w.t.Fatalf("postgres answers %q", word)
	}
	return word
}

// round is the timer's round for the change at this time from now, and gives what it said.
func (w *one) round(id string, from time.Duration) string {
	w.t.Helper()
	return w.ok(w.dir, "round", "-id", id, "-at", time.Now().Add(from).Format(time.RFC3339))
}

// all is what podman keeps of this world, by change: "<kind> <name> <id>", and "runs" for what runs.
func (w *one) all() map[string][]string {
	w.t.Helper()
	found := map[string][]string{}
	for kind, ask := range map[string][]string{"pod": {"pod", "ps"}, "container": {"ps", "-a", "--filter", "label=crate.key"}, "volume": {"volume", "ls"}, "network": {"network", "ls"}} {
		var rows []struct {
			ID, Name, State, Status string
			Names                   []string
			Labels                  map[string]string
		}
		if err := json.Unmarshal([]byte(w.in(w.dir, "podman", append(ask, "--format", "json")...)), &rows); err != nil {
			w.t.Fatal(err)
		}
		for _, r := range rows {
			if id := r.Labels["crate.id"]; strings.HasPrefix(r.Labels["crate.name"], w.name+"-") {
				found[id] = append(found[id], fmt.Sprintf("%s %s%s %s", kind, r.Name, strings.Join(r.Names, ""), r.ID))
				if r.Status == "Running" || r.State == "running" {
					found[id] = append(found[id], "runs "+kind)
				}
				slices.Sort(found[id])
			}
		}
	}
	return found
}

// only is the one change of this world and what it has.
func (w *one) only() (id string, has []string) {
	w.t.Helper()
	all := w.all()
	if len(all) != 1 {
		w.t.Fatalf("expected one change, got %v", all)
	}
	for id, has = range all {
	}
	return id, has
}

func running(has []string) bool {
	return slices.ContainsFunc(has, func(s string) bool { return strings.HasPrefix(s, "runs") })
}

func stopped(has []string) []string {
	return slices.DeleteFunc(slices.Clone(has), func(s string) bool { return strings.HasPrefix(s, "runs") })
}

// keeps says that all is there that was, whether it runs or not.
func (w *one) keeps(when string, was []string) {
	w.t.Helper()
	if _, has := w.only(); !slices.Equal(stopped(has), stopped(was)) {
		w.t.Errorf("%s: expected all kept\n%q, got\n%q", when, stopped(was), stopped(has))
	}
}

func TestCase1ANewFolderAtALandedCommitIsNotTouched(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	dir := w.worktree("new")
	w.landed("new")
	word := w.word(dir)
	id, was := w.only()
	for _, when := range []string{"before the first edit", "after it"} {
		w.round(id, soon)
		if _, has := w.only(); !slices.Equal(has, was) {
			t.Errorf("%s: a round changed %q to %q", when, was, has)
		}
		w.put("new", "code.txt", "edited\n")
	}
	// quiet for a week, it is stopped, and up brings it back with its data
	w.round(id, week)
	w.round(id, 2*week)
	w.keeps("after two quiet weeks", was)
	if _, has := w.only(); running(has) {
		t.Errorf("a quiet change still runs: %q", has)
	}
	if again := w.word(dir); again != word {
		t.Errorf("its data was %s, and is %s", word, again)
	}
	w.keeps("started again", was)
}

func TestCase2AFolderThatMovesKeepsItsWorkspace(t *testing.T) {
	t.Parallel()
	for name, move := range map[string]func(w *one, from, to string){
		"mv":                func(w *one, from, to string) { w.in(w.dir, "mv", from, to) },
		"git worktree move": func(w *one, from, to string) { w.in(w.root, "git", "worktree", "move", from, to) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newOne(t, nil)
			dir, to := w.worktree("before"), w.at("after")
			word := w.word(dir)
			id, was := w.only()
			move(w, dir, to)
			w.round(id, soon)
			w.keeps("just moved", was)
			if name != "mv" { // git knows where it is, though nobody used it there
				w.round(id, week)
				w.keeps("moved, and not used for a week", was)
			}
			if again := w.word(to); again != word {
				t.Errorf("its data was %s, and is %s", word, again)
			}
			w.ok(to, "run", "test", "-e", "/made") // by setup, in a container that is a new one here
			_, was = w.only()
			w.in(w.root, "git", "worktree", "prune") // which forgets a folder moved by hand, though it is in use
			w.round(id, soon)
			w.round(id, week)
			w.keeps("used from its new place, and pruned", was)
		})
	}
}

func TestCase3ARunMeetsNoRoundAndNoOtherRunsChange(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	dir := w.worktree("busy")
	w.word(dir)
	id, _ := w.only()

	// rounds that find it quiet, as fast as they come, against runs that start
	stop, rounds := make(chan struct{}), make(chan int)
	go func() {
		n := 0
		for {
			select {
			case <-stop:
				rounds <- n
				return
			default:
				_ = w.command(w.dir, "round", "-id", id, "-at", time.Now().Add(day).Format(time.RFC3339)).Run()
				n++
			}
		}
	}()
	for i := range 8 {
		if r := w.crate(dir, "run", "sh", "-c", "sleep 0.3; "+ask); r.code != 0 {
			t.Errorf("run %d met a round: exit %d\n%s%s", i, r.code, r.out, r.err)
		}
	}
	close(stop)
	t.Logf("8 runs against %d rounds", <-rounds)

	// a lockfile that changes under a run is for the next one, which waits
	w.ok(dir, "up")
	first := w.command(dir, "run", "sh", "-c", "touch started; for i in 1 2 3 4 5 6; do cat node_modules/lock; sleep 0.5; done")
	var out bytes.Buffer
	first.Stdout = &out
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	for w.crateFile("busy", "started") == "" {
		time.Sleep(20 * time.Millisecond)
	}
	w.put("busy", "package-lock.json", "lock-2\n")
	if got := w.ok(dir, "run", "cat", "node_modules/lock"); got != "lock-2" {
		t.Errorf("the second run met %q", got)
	}
	if err := first.Wait(); err != nil || out.String() != strings.Repeat("lock-1\n", 6) {
		t.Errorf("the first run met a change: %v\n%s", err, out.String())
	}
}

// crateFile is "there" once the file is.
func (w *one) crateFile(folder, path string) string {
	if _, err := os.Stat(filepath.Join(w.dir, folder, path)); err != nil {
		return ""
	}
	return "there"
}

func TestCase4ASetupThatFailedRunsAgainAndTheDataStays(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	dir := w.worktree("setup")
	word := w.word(dir)
	w.put("setup", "package-lock.json", "bad\n")
	w.refused("setup:", dir, "up")
	w.refused("setup:", dir, "up")
	w.refused("setup:", dir, "run", "true")
	w.put("setup", "package-lock.json", "lock-1\n") // the one that passed before the bad one began
	w.ok(dir, "up")
	if got := w.ok(dir, "run", "cat", "node_modules/setups"); got != "ran\nran" {
		t.Errorf("expected setup to have passed twice, got %q", got)
	}
	if again := w.word(dir); again != word {
		t.Errorf("its data was %s, and is %s", word, again)
	}
}

// kill runs crate and, the delay after it makes this podman call, kills what of it and its children has one of these
// names: SIGKILL, by process id. It says whether it killed any.
func (w *one) kill(names, call string, delay time.Duration, dir string, args ...string) (killed bool) {
	w.t.Helper()
	cmd := w.command(dir, args...)
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	for called := false; ; {
		select {
		case <-done:
			return killed
		default:
		}
		all := descendants(cmd.Process.Pid)
		for _, pid := range all {
			line, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
			prog, args, _ := strings.Cut(strings.ReplaceAll(string(line), "\x00", " "), " ")
			called = called || filepath.Base(prog) == "podman" && strings.HasPrefix(args, call+" ")
		}
		if !called || killed {
			continue
		}
		time.Sleep(delay)
		for _, pid := range descendants(cmd.Process.Pid) {
			comm, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
			if slices.Contains(strings.Fields(names), strings.TrimSpace(string(comm))) || pid == cmd.Process.Pid && strings.HasPrefix(names, "crate") {
				killed = syscall.Kill(pid, syscall.SIGKILL) == nil || killed
			}
		}
	}
}

// descendants are pid and all it started, by what /proc says of each one's parent.
func descendants(pid int) []int {
	children := map[int][]int{}
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, path := range stats {
		data, _ := os.ReadFile(path)
		_, rest, _ := strings.Cut(string(data), ") ") // the state, then the parent
		if fields := strings.Fields(rest); len(fields) > 1 {
			child, _ := strconv.Atoi(filepath.Base(filepath.Dir(path)))
			parent, _ := strconv.Atoi(fields[1])
			children[parent] = append(children[parent], child)
		}
	}
	all := []int{pid}
	for i := 0; i < len(all); i++ {
		all = append(all, children[all[i]]...)
	}
	return all
}

// Each kind of kill, at moments spread over the podman calls of an up, a down and a round's stop. After each, one up is
// enough. And the harm of a kill may be another's: podman gives the addresses of a network that went to the next one, so
// a neighbour takes them now and then, and its postgres is its own alone. ONE_PATH_KILLS is the number of each kind.
func TestCase5AfterAKillTheNextUpFinishes(t *testing.T) {
	t.Parallel()
	kills := 6
	if n, err := strconv.Atoi(os.Getenv("ONE_PATH_KILLS")); err == nil {
		kills = n
	}
	storage := func(w *one) (names []string) { // what only podman's storage knows, whose name may be just a pod's id
		for _, line := range strings.Split(w.in(w.dir, "podman", "ps", "-a", "--external", "--format", "{{.Names}} {{.State}}"), "\n") {
			if name, half := strings.CutSuffix(line, " storage"); half {
				names = append(names, name)
			}
		}
		return names
	}
	var worlds []*one
	watch := newOne(t, nil)
	before := storage(watch)
	t.Run("kills", func(t *testing.T) {
		for name, names := range map[string]string{"podman": "podman", "crate and all it runs": "crate podman systemd-run netavark"} {
			w, near := newOne(t, nil), newOne(t, nil)
			worlds = append(worlds, w, near)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w.t, near.t = t, t
				killAndCheck(t, w, near, names, kills)
			})
		}
	})
	for _, w := range worlds {
		w.t = t
		if dead := w.dns(); len(dead) > 0 {
			t.Errorf("DNS files are left of networks that are gone: %v", dead)
		}
	}
	// another test may just be making a container, so what is left is what stays
	left := func() []string {
		return slices.DeleteFunc(storage(watch), func(name string) bool { return slices.Contains(before, name) })
	}
	first := left()
	for range 20 {
		if first = slices.DeleteFunc(first, func(name string) bool { return !slices.Contains(left(), name) }); len(first) == 0 {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Errorf("half-made containers are left: %v", first)
}

func killAndCheck(t *testing.T, w, near *one, names string, kills int) {
	dir, by := w.worktree("kill"), near.worktree("near")
	word, hit, tries, taken, visits := w.word(dir), 0, 0, 0, 0
	for ; hit < kills && tries < 4*kills; tries++ {
		k := []struct {
			verb, call string
			most       time.Duration // about as long as the call takes
		}{{"up", "kube play", 600}, {"up", "run", 400}, {"down", "pod rm", 300}, {"up", "network create", 80}, {"round", "pod stop", 200}, {"down", "network rm", 80}}[tries%6]
		args := []string{k.verb}
		id, _ := w.only()
		switch k.call {
		case "kube play", "run": // by a new definition of the service, and of the tools member
			w.put("kill", "pod.yaml", strings.Replace(born, `"0"`, strconv.Quote(strconv.Itoa(tries)), 1))
			w.put("kill", "crate.toml", w.toml("kill", tries))
		case "network create":
			freed := w.gateway("kill")
			w.ok(dir, "down")
			near.ok(by, "up")
			visits++
			if near.gateway("near") == freed {
				taken++
			}
			for i := range 4 { // asked from an address after another
				near.put("near", "crate.toml", near.toml("near", i))
				near.oneAddress(by)
			}
			near.ok(by, "down")
		case "pod stop":
			args = []string{"round", "-id", id, "-at", time.Now().Add(day).Format(time.RFC3339)}
		}
		delay := k.most * time.Millisecond * time.Duration(tries*7%16) / 16
		if w.kill(names, k.call, delay, dir, args...) {
			hit++
		}
		again := w.word(dir)
		if again != word && k.verb != "down" && k.call != "network create" {
			t.Errorf("%v into podman %s: its data was %s, and is %s", delay, k.call, word, again)
		}
		word = again
		w.oneAddress(dir)
	}
	t.Logf("%d kills in %d tries, and a neighbour took the freed addresses %d of %d times", hit, tries, taken, visits)
	if hit < kills {
		t.Errorf("expected %d kills", kills)
	}
	w.ok(dir, "down")
	if left := w.all(); len(left) > 0 {
		t.Errorf("down leaves %v", left)
	}
}

// oneAddress says that postgres has one address, and that it answers.
func (w *one) oneAddress(dir string) {
	w.t.Helper()
	w.word(dir)
	out := w.ok(dir, "run", "sh", "-c", `nslookup -type=a postgres | sed -n "/^Name/,\$ s/^Address.*: //p" | sort -u`)
	if len(strings.Fields(out)) != 1 {
		w.t.Errorf("postgres has the addresses %q", out)
	}
	w.ok(dir, "run", "wget", "-T", "2", "-qO-", "http://"+out+":5432/born")
}

// toml is the folder's crate.toml, with one more volume of this number, so the tools member is made again.
func (w *one) toml(folder string, n int) string {
	w.t.Helper()
	text, err := os.ReadFile(filepath.Join(w.dir, folder, "crate.toml"))
	if err != nil {
		w.t.Fatal(err)
	}
	return regexp.MustCompile("volumes = .*").ReplaceAllString(string(text), fmt.Sprintf(`volumes = ["node_modules", "more%d"]`, n%4))
}

// gateway is the first address of the folder's workspace's network.
func (w *one) gateway(folder string) string {
	return w.in(w.dir, "podman", "network", "inspect", "--format", "{{range .Subnets}}{{.Gateway}}{{end}}", w.name+"-"+folder)
}

// dns are podman's DNS files of this world's networks.
func (w *one) dns() []string {
	root := w.in("/", "podman", "info", "--format", "{{.Store.RunRoot}}")
	found, err := filepath.Glob(filepath.Join(root, "networks", "aardvark-dns", w.name+"-*"))
	if err != nil {
		w.t.Fatal(err)
	}
	return found
}

// halves are the containers of this world that only podman's storage knows, as a killed podman leaves them.
func (w *one) halves() (found []string) {
	for _, line := range strings.Split(w.in(w.dir, "podman", "ps", "-a", "--external", "--format", "{{.Names}} {{.State}}"), "\n") {
		if strings.HasPrefix(line, w.name) && strings.HasSuffix(line, "storage") {
			found = append(found, line)
		}
	}
	return found
}

// A kill leaves a half-made container only now and then, so this makes one, as podman's storage knows it: with the name of
// the tools member, in a workspace that stopped before it had one.
func TestCase5AHalfMadeContainerIsNoHindrance(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("buildah"); err != nil {
		t.Skip("no buildah to make a half-made container with")
	}
	none := strings.NewReplacer("docker.io/library/busybox:latest", "localhost/no-such-image:1", "IfNotPresent", "Never")
	w := newOne(t, map[string]string{"pod.yaml": none.Replace(born)})
	dir := w.worktree("half")
	w.refused("no-such-image", dir, "up")
	w.in(dir, "buildah", "from", "--pull-never", "--name", w.name+"-half-tools", "docker.io/library/busybox:latest")
	if half := w.halves(); len(half) != 1 {
		t.Fatalf("expected one half-made container, got %v", half)
	}
	w.put("half", "pod.yaml", born)
	w.word(dir)
	if half := w.halves(); len(half) > 0 {
		t.Errorf("up leaves %v", half)
	}
}

func TestCase6ALandKeepsWhatIsNotOnMain(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	dir := w.worktree("land")
	w.put("land", "code.txt", "mine\n")
	sent := w.commit("land", "mine")
	word := w.word(dir)
	id, was := w.only()
	if out := w.ok(dir, "landed", sent); !strings.Contains(out, "kept") {
		t.Fatalf("a commit that the server does not know: %s", out)
	}
	w.landed("land")
	git := func(args ...string) { w.in(dir, "git", args...) }
	for _, c := range []struct {
		name     string
		do, undo func()
	}{
		{"a later commit", func() { w.put("land", "more.txt", "x"); w.commit("land", "more") }, func() { git("reset", "-q", "--hard", sent) }},
		{"a changed file", func() { w.put("land", "code.txt", "x") }, func() { git("checkout", "-q", "code.txt") }},
		{"a new file", func() { w.put("land", "new.txt", "x") }, func() { git("clean", "-fq") }},
		{"an ignored .env", func() { w.put("land", ".env", "KEY=1") }, func() { _ = os.Remove(w.at("land/.env")) }},
		{"an .env in an ignored folder", func() { w.put("land", "build/.env.local", "KEY=1") }, func() { _ = os.RemoveAll(w.at("land/build")) }},
		{"a file only the person's own exclude names", func() { w.put("clone", ".git/info/exclude", "own.txt\n"); w.put("land", "own.txt", "x") },
			func() { _ = os.Remove(w.at("land/own.txt")) }},
		{"a repo in an ignored folder", func() { git("init", "-q", "build/repo") }, func() { _ = os.RemoveAll(w.at("land/build")) }},
		{"an edit hidden from git status", func() { git("update-index", "--skip-worktree", "code.txt"); w.put("land", "code.txt", "x") },
			func() { git("update-index", "--no-skip-worktree", "code.txt"); git("checkout", "-q", "code.txt") }},
		{"an autostash, in a rebase under way", func() {
			w.put("land", "code.txt", "stashed")
			cmd := exec.Command("git", "-c", "sequence.editor=true", "rebase", "-q", "--autostash", "--exec", "false", "HEAD~1")
			cmd.Dir = dir
			_ = cmd.Run() // it stops at the false
			if status := w.in(dir, "git", "status", "--porcelain"); status != "" {
				t.Fatalf("the autostash hides nothing: %s", status)
			}
		}, func() { git("rebase", "--abort"); git("checkout", "-q", "code.txt") }},
	} {
		c.do()
		if out := w.ok(dir, "landed", sent); !strings.Contains(out, "kept") {
			t.Fatalf("%s: the land ended the change: %s", c.name, out)
		}
		w.keeps(c.name, was)
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("%s: the folder is gone", c.name)
		}
		c.undo()
	}
	if again := w.word(dir); again != word {
		t.Errorf("its data was %s, and is %s", word, again)
	}
	w.put("land", "build/out.js", "made by a build")
	if out := w.ok(dir, "landed", sent); out != "" || len(w.all()) > 0 || w.crateFile("", "land") != "" {
		t.Errorf("landed whole, change %s is still here: %s %v", id, out, w.all())
	}
}

func TestCase7AStoppedPostgresKeepsItsRows(t *testing.T) {
	t.Parallel()
	pod := `apiVersion: v1
kind: Pod
metadata:
  name: WORKSPACE-postgres
spec:
  containers:
    - name: postgres
      image: docker.io/library/postgres:17.10
      env: [{name: POSTGRES_HOST_AUTH_METHOD, value: trust}]
      volumeMounts: [{name: WORKSPACE-pgdata, mountPath: /var/lib/postgresql/data}]
  volumes: [{name: WORKSPACE-pgdata, emptyDir: {}}]
`
	w := newOne(t, map[string]string{"pod.yaml": pod})
	w.image = "docker.io/library/postgres:17.10"
	dir := w.worktree("rows")
	sql := func(text string) string {
		return w.ok(dir, "run", "sh", "-c", "until pg_isready -qh postgres; do sleep 0.2; done; psql -qtAh postgres -U postgres -c \""+text+"\"")
	}
	sql("create table t (n int); insert into t values (41)")
	id, _ := w.only()
	w.round(id, day)
	if _, has := w.only(); running(has) {
		t.Fatalf("it still runs: %q", has)
	}
	if got := sql("select n from t"); got != "41" {
		t.Errorf("after a stop: %q", got)
	}
	w.put("rows", "pod.yaml", strings.Replace(pod, "trust}", "trust}, {name: MORE, value: more}", 1))
	if got := sql("select n from t"); got != "41" {
		t.Errorf("after its definition changed: %q", got)
	}
}

func TestCase8NothingIsRemovedOnASignThatMayLie(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	dir := w.worktree("deep/er/work")
	word := w.word(dir)
	id, was := w.only()

	w.in(w.dir, "cp", "-a", dir, w.at("copy"))
	w.refused("copy", w.at("copy"), "up")
	w.refused("copy", w.at("copy"), "down")
	w.keeps("a folder copied from it", was)

	// a program that fails, or answers nothing, for one kind of question
	real, _ := exec.LookPath("podman")
	fake := func(prog, script string) {
		w.path = w.at("bin") + ":" + os.Getenv("PATH")
		w.put("bin", prog, "#!/bin/sh\n"+script+"\nexec "+strings.Replace(real, "podman", prog, 1)+" \"$@\"\n")
		_ = os.Chmod(w.at("bin/"+prog), 0o755)
	}
	for _, kind := range []string{"pod", "volume", "network"} {
		for _, answer := range []string{"exit 125", "exit 0", "echo null; exit 0"} {
			fake("podman", `[ "$1" = `+kind+` ] && { `+answer+`; }`)
			w.crate(w.dir, "round", "-id", id, "-at", time.Now().Add(week).Format(time.RFC3339))
			if r := w.crate(dir, "up"); r.code == 0 {
				t.Errorf("podman %s says %q, and up passed", kind, answer)
			}
		}
	}
	_ = os.Remove(w.at("bin/podman"))
	fake("git", "exit 128")
	w.round(id, week)
	w.path = os.Getenv("PATH")
	if _, has := w.only(); !slices.Equal(has, was) || !running(has) {
		t.Errorf("podman and git that fail: expected nothing changed, got %q", has)
	}

	// a disk that does not answer, for as long as a week
	if err := os.Chmod(w.at("deep"), 0); err != nil {
		t.Fatal(err)
	}
	w.round(id, soon)
	w.round(id, week)
	if _, has := w.only(); !slices.Equal(has, was) {
		t.Errorf("a disk that does not answer: expected nothing changed, got %q", has)
	}
	_ = os.Chmod(w.at("deep"), 0o755)

	// the folder's parent is gone, and back within the week, which then begins again
	if err := os.Rename(w.at("deep"), w.at("away")); err != nil {
		t.Fatal(err)
	}
	w.round(id, soon)
	w.keeps("no folder", was)
	if _, has := w.only(); running(has) {
		t.Errorf("no folder, and it runs: %q", has)
	}
	_ = os.Rename(w.at("away"), w.at("deep"))
	w.round(id, soon)
	if again := w.word(dir); again != word {
		t.Errorf("its data was %s, and is %s", word, again)
	}
	_, was = w.only()
	if err := os.RemoveAll(w.at("deep")); err != nil {
		t.Fatal(err)
	}
	w.round(id, week)
	w.round(id, week+6*24*time.Hour)
	w.keeps("six days with no folder", was)
	w.round(id, week+7*24*time.Hour+time.Minute)
	if left := w.all(); len(left) > 0 {
		t.Errorf("a week with no folder: %v", left)
	}
}

func TestCase9ARunMeetsWhatTheFolderHoldsNow(t *testing.T) {
	t.Parallel()
	app := `apiVersion: v1
kind: Pod
metadata:
  name: web
spec:
  containers:
    - name: web
      image: example.invalid/web:VERSION
      env: [{name: WORD, value: app-1}]
      livenessProbe: {exec: {command: ["wget", "-qO-", "http://127.0.0.1:8000/cgi-bin/say"]}}
`
	w := newOne(t, map[string]string{
		"deploy/app.yaml": app,
		"deploy/dev.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: values\ndata:\n  key: value\n",
		"web/cgi-bin/say": "#!/bin/sh\necho; echo $WORD; cat ../../code.txt ../../at-start\n",
	})
	toml, _ := os.ReadFile(w.at("clone/crate.toml"))
	w.put("clone", "crate.toml", string(toml)+"[[apps]]\nname = \"web\"\nfolder = \"deploy\"\ncommand = \"cp node_modules/lock at-start; chmod +x web/cgi-bin/say; trap 'exit 0' TERM; httpd -f -p 8000 -h web & wait\"\n")
	w.commit("clone", "an app")
	dir := w.worktree("edit")
	meets := func(what, want string) {
		t.Helper()
		if got := strings.Join(strings.Fields(w.ok(dir, "run", "wget", "-qO-", "http://web:8000/cgi-bin/say")), " "); got != want {
			t.Errorf("after an edit of %s, run met %q, not %q", what, got, want)
		}
	}
	meets("nothing", "app-1 code-1 lock-1")
	_, was := w.only()
	w.put("edit", "code.txt", "code-2\n")
	meets("the code", "app-1 code-2 lock-1")
	w.keeps("an edit of the code", was)
	w.put("edit", "package-lock.json", "lock-2\n")
	meets("the lockfile", "app-1 code-2 lock-2")
	w.put("edit", "deploy/app.yaml", strings.Replace(app, "app-1", "app-2", 1))
	meets("the app's definition", "app-2 code-2 lock-2")

	_, was = w.only()
	var took []time.Duration
	for range 5 {
		took = append(took, w.crate(dir, "run", "true").took)
	}
	slices.Sort(took)
	t.Logf("a run with nothing changed: %v, the middle one of %v", took[2], took)
	if _, has := w.only(); !slices.Equal(has, was) {
		t.Errorf("runs with nothing changed made %q of %q", has, was)
	}
}

// A name in use is said to the owner and never taken, whether another change has it or it is from before there were ids.
// What is from before goes with the down of its own folder.
func TestANameInUseIsAConflict(t *testing.T) {
	t.Parallel()
	w := newOne(t, map[string]string{"package-lock.json": "lock\n", ".crate/Containerfile": "FROM " + wsAlpine + "\n", "setup.sh": "true\n"})
	toml, _ := os.ReadFile(w.at("clone/crate.toml"))
	w.put("clone", "crate.toml", strings.Replace(string(toml), "[dev]\ninputs = [", "[dev]\nimage = \"docker.io/library/alpine\"\ninputs = [\".crate/Containerfile\", ", 1))
	w.commit("clone", "the dev image of the other tests")
	w.ws.root = w.at("clone")
	w.tagDevImage()

	dir := w.worktree("same")
	word := w.word(dir)
	w.in(w.root, "git", "worktree", "move", dir, w.at("moved"))
	w.in(w.root, "git", "worktree", "add", "-q", "-b", "second", dir)
	w.refused("conflict", dir, "up")
	if again := w.word(w.at("moved")); again != word {
		t.Errorf("its data was %s, and is %s", word, again)
	}

	old := w.worktree("old")
	cmd := w.command(old, "up")
	cmd.Path = crateBin
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the up of before: %v\n%s", err, out)
	}
	w.refused("conflict", old, "up")
	if left := w.leftoversOf("old"); len(left) < 5 {
		t.Errorf("a refused up took %v", left)
	}
	w.ok(old, "down")
	if left := w.leftoversOf("old"); len(left) > 0 {
		t.Errorf("the down of what is from before leaves %v", left)
	}
	w.word(old)
}

// leftoversOf are the names podman keeps that are the folder's workspace's.
func (w *one) leftoversOf(folder string) (found []string) {
	own := regexp.MustCompile("^" + w.name + "-" + folder + "(-|$)")
	for _, ask := range [][]string{{"pod", "ps", "--format", "{{.Name}}"}, {"ps", "-a", "--format", "{{.Names}}"}, {"volume", "ls", "--format", "{{.Name}}"}, {"network", "ls", "--format", "{{.Name}}"}} {
		for _, name := range strings.Fields(w.in(w.dir, "podman", ask...)) {
			if own.MatchString(name) {
				found = append(found, ask[0]+" "+name)
			}
		}
	}
	return found
}

var _ = context.Background
