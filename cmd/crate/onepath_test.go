package main_test

// The one path, by the cases it was designed for: what a person or an agent sees of a workspace, on real podman and
// real git. Each world is a throwaway repo with worktrees, whose names begin with opc and this run's number, and it ends
// what it made by crate's own down. A round is always for one change. What must not be broken on a real podman, not even
// once to see a test fail, is asked of a stand-in (onepath_standin_test.go).

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	day  = 25 * time.Hour     // past the day after which a quiet change stops
	week = 8 * 24 * time.Hour // past the week after which one with no folder goes
)

var serial atomic.Int64

// one is a repo with a server, a main clone and worktrees beside it.
type one struct {
	t     *testing.T
	dir   string // which holds them all
	root  string // the main clone
	name  string // the repo's
	slice string // crate's slice for this test's runs, so its line and its units are the test's own
	env   []string
	path  string // the PATH crate runs with
	base  string // the one it has when nothing is made to fail
}

// counts is the part that each machine file has.
const counts = "[count]\ncheck = 1\nattempt = 1\n"

const busybox = "docker.io/library/busybox"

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
	w := newWorld(t, os.Getenv("PATH"), busybox, files)
	w.tagDevImage(busybox)
	return w
}

// newWorld is a world whose crate finds its programs in path, with image as the dev image's name.
func newWorld(t *testing.T, path, image string, files map[string]string) *one {
	t.Helper()
	dir := t.TempDir()
	w := &one{t: t, dir: dir, root: filepath.Join(dir, "clone"), slice: testSliceName(),
		name: fmt.Sprintf("opc%dx%d", os.Getpid(), serial.Add(1)), path: path, base: path}
	stopUserSlices(t, w.slice)
	all := map[string]string{
		"crate.toml": fmt.Sprintf("crate = \"5\"\nname = %q\nservices = \"pod.yaml\"\n[dev]\nimage = %q\n"+
			"inputs = [\".crate/Containerfile\", \"package-lock.json\"]\n[tools]\nsetup = \"sh setup.sh\"\nvolumes = [\"node_modules\"]\n", w.name, image),
		".crate/Containerfile": "FROM " + image + "\n",
		"package-lock.json":    "lock-1\n",
		"setup.sh":             "! grep bad package-lock.json && cp package-lock.json node_modules/lock && echo ran >> node_modules/setups && touch /made\n",
		"pod.yaml":             born,
		"code.txt":             "code-1\n",
		".gitignore":           "node_modules\n.env\nbuild\n",
	}
	for path, text := range files {
		all[path] = text
	}
	for path, text := range all {
		w.put("clone", path, text)
	}
	w.put(".", "machine.toml", counts)
	w.in(dir, "git", "init", "-q", "--bare", "server.git")
	w.in(w.root, "git", "init", "-q", "-b", "main")
	w.in(w.root, "git", "config", "user.name", "t")
	w.in(w.root, "git", "config", "user.email", "t@t")
	w.in(w.root, "git", "remote", "add", "server", filepath.Join(dir, "server.git"))
	w.commit("clone", "init")
	w.landed("clone")
	t.Cleanup(func() {
		w.path, w.env = w.base, nil
		w.end()
		if left := w.all(); len(left) > 0 {
			t.Errorf("down leaves %v", left)
		}
	})
	return w
}

// tagDevImage has the machine hold the repo's dev image: it is from, under the tag that crate gives it.
func (w *one) tagDevImage(from string) {
	w.t.Helper()
	listing := w.in(w.root, "git", "ls-tree", "-r", "HEAD", "--", ".crate/Containerfile", "package-lock.json")
	sum := sha256.Sum256([]byte(listing + "\n"))
	image, _, tagged := strings.Cut(from, ":")
	if !tagged {
		from += ":latest"
	}
	if exec.Command("podman", "image", "exists", from).Run() != nil {
		w.in(w.dir, "podman", "pull", "-q", from)
	}
	w.in(w.dir, "podman", "tag", from, fmt.Sprintf("%s:%x", image, sum[:8]))
}

// end ends each change of this world: by a down in each of its folders, and by a down of its path for one that has none.
func (w *one) end() {
	_ = filepath.WalkDir(w.dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == ".git" {
			w.crate(filepath.Dir(path), "down")
		}
		if err == nil && d.Name() == ".git" && d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	for folder := range w.all() {
		w.crate(w.dir, "down", folder)
	}
}

// aged has the rounds of this change have found no folder for so long, the last of them an hour ago.
func (w *one) aged(folder string, d time.Duration) {
	w.t.Helper()
	at := func(ago time.Duration) string { return time.Now().Add(-ago).Format(time.RFC3339) }
	w.put(note(folder), "absent", at(d)+" "+at(time.Hour))
}

// note is the folder of crate's notes of a change.
func note(folder string) string {
	return "state/crate/changes/" + fmt.Sprintf("%x", sha256.Sum256([]byte(folder)))[:32]
}

// idle has nobody use or edit the change for so long.
func (w *one) idle(folder string, d time.Duration) {
	w.t.Helper()
	then := time.Now().Add(-d)
	for _, file := range strings.Fields(w.in(folder, "git", "ls-files")) {
		must(w.t, os.Chtimes(filepath.Join(folder, file), then, then))
	}
	must(w.t, os.Chtimes(w.at("state/crate/changes/"+w.name+"-"+filepath.Base(folder)+".lock"), then, then))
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
	if prog == "podman" && w.base != os.Getenv("PATH") {
		prog = filepath.Join(filepath.Dir(w.things()), "podman")
	}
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
	cmd := exec.Command(crateBin, args...)
	cmd.Dir = dir
	cmd.Env = append(filterEnv(os.Environ(), "PATH", "CONTAINER_HOST", "CRATE_LIMIT_SCALE"),
		"PATH="+w.path, "CRATE_SLICE="+w.slice, "CRATE_JOURNAL=off", "CRATE_MACHINE="+w.at("machine.toml"),
		"XDG_STATE_HOME="+w.at("state"), "XDG_CONFIG_HOME="+w.at("config"), "CRATE_LOGS="+w.at("logs"), "CRATE_EVENTS="+w.at("events"),
		"WORKSPACE_ROUTER="+w.name+"-router", "WORKSPACE_ROUTER_PORT=1", "WORKSPACE_ROUTER_STATE="+w.at("router"))
	cmd.Env = append(cmd.Env, w.env...)
	return cmd
}

func (w *one) crate(dir string, args ...string) result {
	w.t.Helper()
	cmd := w.command(dir, args...)
	var out, errb bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(""), &out, &errb // no terminal, as /dev/null seems one to crate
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

// ask waits a few seconds, as up does not wait for a service that has no port to name, and says what it answers.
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

// round is the timer's round for the change, and gives what it said.
func (w *one) round(folder string) string {
	w.t.Helper()
	return w.ok(w.dir, "round", "-act", folder)
}

// all is what podman keeps of this world, by its folder: "<kind> <name> <id>", and "runs <kind>" for what runs.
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
			if id := r.Labels["crate.folder"]; strings.HasPrefix(r.Labels["crate.name"], w.name+"-") {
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
func (w *one) only() (folder string, has []string) {
	w.t.Helper()
	all := w.all()
	if len(all) != 1 {
		w.t.Fatalf("expected one change, got %v", all)
	}
	for folder, has = range all {
	}
	return folder, has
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
	_, was := w.only()
	for _, when := range []string{"before the first edit", "after it"} {
		w.round(dir)
		if _, has := w.only(); !slices.Equal(has, was) {
			t.Errorf("%s: a round changed %q to %q", when, was, has)
		}
		w.put("new", "code.txt", "edited\n")
	}
	// quiet for a week, it is stopped, and up brings it back with its data
	for range 2 {
		w.idle(dir, week)
		w.round(dir)
	}
	w.keeps("after two quiet weeks", was)
	if _, has := w.only(); running(has) {
		t.Errorf("a quiet change still runs: %q", has)
	}
	if again := w.word(dir); again != word {
		t.Errorf("its data was %s, and is %s", word, again)
	}
	w.keeps("started again", was)
}

func TestCase2AFolderThatMovesStartsWithNewDataAndFindsTheOldWhereItWas(t *testing.T) {
	t.Parallel()
	for name, move := range map[string]func(w *one, from, to string){
		"mv":                func(w *one, from, to string) { w.in(w.dir, "mv", from, to) },
		"git worktree move": func(w *one, from, to string) { w.in(w.root, "git", "worktree", "move", from, to) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newOne(t, nil)
			dir, to, same := w.worktree("before"), w.at("after"), w.at("other/before")
			must(t, os.Mkdir(w.at("other"), 0o755))
			word := w.word(dir)
			_, was := w.only()
			move(w, dir, to)
			w.round(dir)
			w.keeps("just moved", was)
			if at := w.word(to); at == word {
				t.Error("in its new place it has the data of the old one")
			}
			if has := w.all()[dir]; !slices.Equal(stopped(has), stopped(was)) {
				t.Errorf("the old data: expected\n%q, got\n%q", was, has)
			}
			w.ok(to, "down")
			move(w, to, dir)
			if again := w.word(dir); again != word {
				t.Errorf("moved back, its data was %s, and is %s", word, again)
			}
			w.refused("a folder is at", w.dir, "down", dir)
			move(w, dir, same) // by the same name, which the old place holds
			w.refused("crate down "+dir, same, "up")
			w.ok(w.dir, "down", dir)
			if at := w.word(same); at == word {
				t.Error("after the end of the old place, its data is there")
			}
		})
	}
}

// A worktree made again at its place has what is there, and its commands meet the new folder, not the one that was deleted.
func TestCase2AWorktreeMadeAgainAtItsPlaceIsItself(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	dir := w.worktree("again")
	word := w.word(dir)
	w.in(w.root, "git", "worktree", "remove", "--force", dir)
	w.in(w.root, "git", "worktree", "add", "-q", "-b", "second", dir)
	w.put("again", "code.txt", "second\n")
	if got := w.ok(dir, "run", "cat", "code.txt"); got != "second" {
		t.Errorf("a command in it reads %q", got)
	}
	if again := w.word(dir); again != word {
		t.Errorf("its data was %s, and is %s", word, again)
	}
	w.ok(dir, "down")
	if again := w.word(dir); again == word {
		t.Error("after a down, its data is there")
	}
}

func TestCase3ARunMeetsNoRoundAndNoOtherRunsChange(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	dir := w.worktree("busy")
	w.word(dir)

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
				w.idle(dir, day)
				_ = w.command(w.dir, "round", "-act", dir).Run()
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
	first.Stdin, first.Stdout = strings.NewReader(""), &out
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
	w.refused("crate run --no-setup", dir, "run", "true")
	in := w.crate(dir, "run", "--no-setup", "cat", "node_modules/setups", "package-lock.json") // the way in to mend it
	if in.code != 0 || in.out != "ran\nbad\n" || !strings.Contains(in.err, "does not match") {
		t.Errorf("a command with no setup: exit %d, %q\n%s", in.code, in.out, in.err)
	}
	w.refused("setup:", dir, "run", "true")
	w.put("setup", "package-lock.json", "lock-1\n") // the one that passed before the bad one began
	w.ok(dir, "up")
	if in := w.crate(dir, "run", "--no-setup", "true"); in.code != 0 || in.err != "" {
		t.Errorf("--no-setup where all matches: exit %d, %q", in.code, in.err)
	}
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
			called = called || filepath.Base(prog) == "podman" && strings.Contains(" "+args, " "+call+" ") // the engine's own flags come first
		}
		if !called || killed {
			time.Sleep(time.Millisecond)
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

// descendants are pid and all it started, by what /proc says of each one's threads.
func descendants(pid int) []int {
	all := []int{pid}
	for i := 0; i < len(all); i++ {
		lists, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/children", all[i]))
		for _, list := range lists {
			data, _ := os.ReadFile(list)
			for _, field := range strings.Fields(string(data)) {
				child, _ := strconv.Atoi(field)
				all = append(all, child)
			}
		}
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
	// where a removal looks for them: were they elsewhere, it would find none and say nothing
	files := w.dns()
	if len(files) == 0 {
		t.Fatal("podman has no DNS file of a network that is there, where crate takes them away")
	}
	pid, _ := os.ReadFile(filepath.Join(filepath.Dir(files[0]), "aardvark.pid"))
	if name, _ := os.ReadFile("/proc/" + strings.TrimSpace(string(pid)) + "/comm"); string(name) != "aardvark-dns\n" {
		t.Errorf("the process %q that podman notes as its DNS server is %q", pid, name)
	}
	for ; hit < kills && tries < 4*kills; tries++ {
		k := []struct {
			verb, call string
			most       time.Duration // about as long as the call takes
		}{{"up", "kube play", 300}, {"up", "run", 200}, {"down", "pod rm", 200}, {"up", "network create", 60}, {"round", "pod stop", 150}, {"down", "network rm", 60}}[tries%6]
		args := []string{k.verb}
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
			w.idle(dir, day)
			args = append(args, "-act", dir)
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
	out := w.ok(dir, "run", "sh", "-c", "("+ask+`) >&2 && at=$(nslookup -type=a postgres | sed -n "/^Name/,\$ s/^Address.*: //p" | sort -u) &&
echo "$at" && wget -T 2 -qO- "http://$at:5432/born" >&2`)
	if len(strings.Fields(out)) != 1 {
		w.t.Errorf("postgres has the addresses %q", out)
	}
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

// queue has the server land what enters its queue, as crate's does, once the file hold is gone: main moves and the entry goes,
// and a while after that it says so. "waiting" is there until then. With the file reject, it lands nothing.
func (w *one) queue() {
	w.t.Helper()
	w.in(w.root, "git", "push", "-q", "server", "main")
	w.put("server.git/hooks", "post-receive", `#!/bin/sh
while read old new ref; do
	case $ref in refs/queue/*) ;; *) continue ;; esac
	touch `+w.at("waiting")+`
	while [ -e `+w.at("hold")+` ]; do sleep 0.02; done
	if [ -e `+w.at("reject")+` ]; then echo "crate: not landed: its check failed"; git update-ref -d $ref; continue; fi
	main=$(git rev-parse main) as=$new
	git merge-base --is-ancestor $main $new ||
		as=$(git -c user.name=t -c user.email=t@t commit-tree -p $main -m "$(git log -1 --format=%s $new)" $(git merge-tree --write-tree $main $new))
	git update-ref refs/heads/main $as && git update-ref -d $ref && sleep 0.5 && git update-ref refs/landed/$new $as
	echo "crate: landed"
done
`)
	must(w.t, os.Chmod(w.at("server.git/hooks/post-receive"), 0o755))
}

// land runs crate land in the folder, does something while it waits for its verdict, and gives what it said.
func (w *one) land(dir string, while func()) string {
	w.t.Helper()
	w.put(".", "hold", "")
	_ = os.Remove(w.at("waiting"))
	cmd := w.command(dir, "land")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	must(w.t, cmd.Start())
	stuck := time.AfterFunc(2*time.Minute, func() { _ = cmd.Process.Kill() })
	defer stuck.Stop()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for w.crateFile("", "waiting") == "" {
		select {
		case err := <-ended:
			w.t.Fatalf("crate land in %s sent nothing: %v\n%s", filepath.Base(dir), err, out.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	while()
	must(w.t, os.Remove(w.at("hold")))
	if err := <-ended; err != nil {
		w.t.Errorf("crate land in %s: %v\n%s", filepath.Base(dir), err, out.String())
	}
	return out.String()
}

func TestCase6ALandedFolderGoesAndOneWithMoreStays(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	w.claims("clone", "landed")
	w.queue()
	dir := w.worktree("land")
	word := w.word(dir)
	folder, was := w.only()

	// a command is in the workspace when the land has its verdict, and writes one more file before it ends
	w.put("land", "code.txt", "code-2\n")
	w.commit("land", "two")
	busy := w.command(dir, "run", "sh", "-c", "touch build/in; while [ ! -e build/done ]; do sleep 0.1; done; echo more >late.txt")
	busy.Stdin = strings.NewReader("")
	w.put("land", "build/ignored", "")
	must(t, busy.Start())
	for w.crateFile("land", "build/in") == "" {
		time.Sleep(20 * time.Millisecond)
	}
	said := w.land(dir, func() {
		time.AfterFunc(5*time.Second, func() { _ = os.WriteFile(filepath.Join(dir, "build/done"), nil, 0o644) })
	})
	must(t, busy.Wait())
	if !strings.Contains(said, "waits for crate run sh -c") || !strings.Contains(said, "kept: it holds late.txt") {
		t.Errorf("a land beside a command said\n%s", said)
	}
	w.keeps("kept for a file", was)
	if again := w.word(dir); again != word {
		t.Errorf("its data was %s, and is %s", word, again)
	}

	// then all of it is committed, and lands
	w.commit("land", "three")
	said = w.land(dir, func() {})
	if left := w.all()[folder]; len(left) > 0 || w.crateFile("", "land") != "" {
		t.Errorf("a landed folder leaves %v\n%s", left, said)
	}
	if volume(w.name+"-land.landed") || volume("landed") {
		t.Errorf("a landed folder leaves its claim: its own %v, the account's %v", volume(w.name+"-land.landed"), volume("landed"))
	}
	if got := w.in(w.root, "git", "log", "--format=%s", "-1"); got != "three" {
		t.Errorf("the main clone is at %q", got)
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
	w := newWorld(t, os.Getenv("PATH"), "docker.io/library/postgres", map[string]string{"pod.yaml": pod})
	w.tagDevImage("docker.io/library/postgres:17.10")
	dir := w.worktree("rows")
	sql := func(text string) string {
		return w.ok(dir, "run", "sh", "-c", "until pg_isready -qh postgres; do sleep 0.2; done; psql -qtAh postgres -U postgres -c \""+text+"\"")
	}
	sql("create table t (n int); insert into t values (41)")
	w.idle(dir, day)
	w.round(dir)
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
	_, was := w.only()

	copied := w.at("copy")
	w.in(w.dir, "cp", "-a", dir, copied) // it has the git directory of the first
	if w.word(copied) == word {
		t.Error("a copy has the data of the first")
	}
	w.ok(copied, "down")
	w.keeps("a copy of it, up and down", was)

	// a git that fails (a podman that does: onepath_standin_test.go)
	w.put("bin", "git", "#!/bin/sh\nexit 128\n")
	must(t, os.Chmod(w.at("bin/git"), 0o755))
	w.idle(dir, week)
	w.path = w.at("bin") + ":" + w.base
	w.round(dir)
	w.path = w.base
	if _, has := w.only(); !slices.Equal(has, was) || !running(has) {
		t.Errorf("a git that fails: expected nothing changed, got %q", has)
	}

	w.put("deep/er/work", "code.txt", "code-1\n") // an edit, so it is not quiet

	// a disk that does not answer, and one that is not mounted, for as long as a week
	for name, c := range map[string]struct{ do, undo func() error }{
		"does not answer": {func() error { return os.Chmod(w.at("deep"), 0) }, func() error { return os.Chmod(w.at("deep"), 0o755) }},
		"is not mounted":  {func() error { return os.Rename(w.at("deep"), w.at("away")) }, func() error { return os.Rename(w.at("away"), w.at("deep")) }},
	} {
		must(t, c.do())
		w.aged(dir, week)
		w.round(dir)
		must(t, c.undo())
		w.round(dir) // which finds the folder, so its week is over
		if _, has := w.only(); !slices.Equal(has, was) {
			t.Errorf("a disk that %s: expected nothing changed, got %q", name, has)
		}
	}

	// the folder is gone, and back within the week, which then begins again
	must(t, os.Rename(dir, w.at("away")))
	w.round(dir)
	w.keeps("no folder", was)
	if _, has := w.only(); running(has) {
		t.Errorf("no folder, and it runs: %q", has)
	}
	must(t, os.Rename(w.at("away"), dir))
	w.round(dir)
	if again := w.word(dir); again != word {
		t.Errorf("its data was %s, and is %s", word, again)
	}
	_, was = w.only()
	must(t, os.RemoveAll(dir))
	w.aged(dir, 6*24*time.Hour)
	w.round(dir)
	w.keeps("six days with no folder", was)
	w.aged(dir, 7*24*time.Hour+time.Minute)
	w.round(dir)
	if left := w.all(); len(left) > 0 {
		t.Errorf("a week with no folder: %v", left)
	}
}

// An app that reads its code once, at its start, runs what the folder holds now: a run after an edit starts it again. One
// that takes edits by itself says so, and is left alone.
func TestARunMeetsAnAppOfTheCodeAsItIsNow(t *testing.T) {
	t.Parallel()
	app := func(name string) string {
		return "apiVersion: v1\nkind: Pod\nmetadata:\n  name: " + name + "\nspec:\n  containers:\n    - name: " + name + "\n      image: example.invalid/" + name + ":VERSION\n" +
			"      livenessProbe: {exec: {command: [\"wget\", \"-qO-\", \"http://127.0.0.1:8000/\"]}}\n"
	}
	values := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: values\ndata:\n  key: value\n"
	w := newOne(t, map[string]string{"web/app.yaml": app("web"), "web/dev.yaml": values, "api/app.yaml": app("api"), "api/dev.yaml": values,
		"src/main": "one\n", "src/old": "", "other/main": "one\n"})
	toml, _ := os.ReadFile(w.at("clone/crate.toml"))
	for _, a := range []string{"web", "api"} {
		toml = fmt.Appendf(toml, "[[apps]]\nname = %q\nfolder = %[1]q\ninputs = [\"src\"]\n"+
			"command = \"mkdir /tmp/www; cat src/* >/tmp/www/index.html; trap 'exit 0' TERM; httpd -f -p 8000 -h /tmp/www & wait\"\n%s", a, map[string]string{"api": "reload = true\n"}[a])
	}
	w.put("clone", "crate.toml", string(toml))
	w.commit("clone", "two apps")
	dir := w.worktree("edit")
	meets := func(after, want string) {
		t.Helper()
		if got := strings.Join(strings.Fields(w.ok(dir, "run", "sh", "-c", "wget -qO- http://web:8000/; echo -; wget -qO- http://api:8000/")), " "); got != want {
			t.Errorf("after %s, run met %q, not %q", after, got, want)
		}
	}
	meets("nothing", "one - one")
	w.put("edit", "src/main", "two\n")
	if said := w.ok(dir, "status", dir); !regexp.MustCompile(`edit +running +no `).MatchString(said) {
		t.Errorf("an edit of the code, and status says\n%s", said)
	}
	meets("an edit", "two - one")
	w.put("edit", "src/new", "new\n")
	meets("a new file", "two new - one")
	must(t, os.Remove(w.at("edit/src/new")))
	meets("a file removed", "two - one")
	must(t, os.Remove(w.at("edit/src/old")))
	must(t, os.Symlink("nowhere", w.at("edit/src/zlink")))
	w.ok(dir, "run", "true")
	must(t, os.Remove(w.at("edit/src/zlink")))
	w.ok(dir, "run", "true")

	_, was := w.only()
	w.put("edit", "other/main", "two\n")
	w.put("edit", "node_modules/x", "")
	meets("an edit of no app's", "two - one")
	w.commit("edit", "the same files, committed")
	meets("a commit of the same files", "two - one")
	if _, has := w.only(); !slices.Equal(has, was) {
		t.Errorf("an app was made again with nothing of it changed: %q of %q", has, was)
	}
}

// An edit of the code restarts the app that is there, so it needs nobody to leave, and no value that up -e gave: that lives as
// long as the workspace. What must make the app again takes the value from there, or says that it cannot before it takes
// anything away.
func TestAnEditRestartsTheApp(t *testing.T) {
	t.Parallel()
	w := newOne(t, map[string]string{"src/main": "one\n", "web/dev.yaml": "", "web/app.yaml": `apiVersion: v1
kind: Pod
metadata:
  name: web
spec:
  initContainers:
    - name: first
      image: example.invalid/web:VERSION
      command: ["sh", "-c", "echo first >>node_modules/inits"]
  containers:
    - name: web
      image: example.invalid/web:VERSION
      livenessProbe: {exec: {command: ["wget", "-qO-", "http://127.0.0.1:8000/"]}}
`})
	toml, _ := os.ReadFile(w.at("clone/crate.toml"))
	w.put("clone", "crate.toml", string(toml)+"[[apps]]\nname = \"web\"\nfolder = \"web\"\ninputs = [\"src\"]\n"+
		"command = \"mkdir -p /tmp/www; (cat src/main; echo $GIVEN; wc -l <node_modules/inits) >/tmp/www/index.html; trap 'exit 0' TERM; httpd -f -p 8000 -h /tmp/www & wait\"\n")
	w.commit("clone", "an app")
	dir := w.worktree("edit")
	w.env = []string{"GIVEN=a\"b  c"}
	w.ok(dir, "up", "-e", "GIVEN")
	w.env = nil // another shell
	pod := func() string {
		_, has := w.only()
		return strings.Join(slices.DeleteFunc(has, func(s string) bool { return !strings.HasPrefix(s, "pod "+w.name+"-edit-web") }), "")
	}
	meets := func(after, want string) {
		t.Helper()
		r := w.crate(dir, "run", "wget", "-qO-", "http://web:8000/")
		if got := strings.Join(strings.Fields(r.out), " "); r.code != 0 || got != want || r.took > 15*time.Second {
			t.Errorf("after %s, in %v, a run met %q, not %q\n%s", after, r.took, got, want, r.err)
		}
	}
	meets("nothing", `one a"b c 1`)
	was := pod()

	long := w.command(dir, "run", "sh", "-c", "touch node_modules/in; while [ ! -e node_modules/out ]; do sleep 0.1; done")
	must(t, long.Start())
	w.ok(dir, "run", "sh", "-c", "while [ ! -e node_modules/in ]; do sleep 0.1; done")
	w.put("edit", "src/main", "two\n")
	meets("an edit beside another run", `two a"b c 2`)
	must(t, os.WriteFile(w.at("edit/src/secret"), nil, 0))
	meets("a file that nobody can read", `two a"b c 3`)
	if r := w.crate(dir, "up"); r.code != 0 || r.took > 15*time.Second {
		t.Errorf("an up beside a run, in %v\n%s", r.took, r.err)
	}
	if now := pod(); now != was {
		t.Errorf("an edit made the app again: %q, not %q", now, was)
	}
	w.ok(dir, "run", "touch", "node_modules/out")
	must(t, long.Wait())

	w.put("edit", "package-lock.json", "lock-2\n")
	meets("an edit of the lockfile", `two a"b c 4`)
	if was = pod(); was == "" {
		t.Error("no app")
	}
	w.in(w.dir, "podman", "secret", "rm", w.name+"-edit.passed")
	w.put("edit", "package-lock.json", "lock-3\n")
	w.refused("run crate up with each -e again", dir, "run", "true")
	if now := pod(); now != was {
		t.Errorf("a run that cannot make the app again took it away: %q, not %q", now, was)
	}
	w.ok(dir, "run", "--no-setup", "true")
	w.env = []string{"GIVEN=again"}
	w.ok(dir, "up", "-e", "GIVEN")
	meets("a new value", `two again 5`)
	w.ok(dir, "down")
	if left := w.in(w.dir, "podman", "secret", "ls", "--format", "{{.Name}}"); strings.Contains(left, w.name) {
		t.Errorf("a down leaves %q", left)
	}
}

// A service that has ended is said at once, and holds no command back. So is one that podman starts again and again, which may
// be listed as running at a look.
func TestAServiceThatEndsIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	for _, policy := range []string{"Never", "Always"} {
		t.Run(policy, func(t *testing.T) {
			t.Parallel()
			w := newOne(t, map[string]string{"pod.yaml": strings.NewReplacer("httpd -f", "echo no disk; exit 3; httpd -f", "      env:", "      ports: [{containerPort: 5432}]\n      env:",
				"  containers:", "  restartPolicy: "+policy+"\n  containers:").Replace(born)})
			dir := w.worktree("ends")
			for range 3 {
				r := w.crate(dir, "run", "true")
				said := strings.Contains(r.err, "the service postgres has ended") && strings.Contains(r.err, "no disk")
				if r.code != 0 || r.took > 15*time.Second || !said {
					t.Errorf("a run beside a service that ended: exit %d after %v\n%s", r.code, r.took, r.err)
				}
			}
		})
	}
}

// A dev image is of the commit. What is edited of its inputs since is not in it, and crate says so.
func TestAnEditOfTheDevImagesInputsIsSaid(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	dir := w.worktree("image")
	says := func(when, want string) {
		t.Helper()
		for _, verb := range [][]string{{"up"}, {"run", "true"}} {
			if r := w.crate(dir, verb...); r.code != 0 || strings.Contains(r.err, "is not in the dev image") != (want != "") || !strings.Contains(r.err, want) {
				t.Errorf("%s, crate %v says\n%s", when, verb, r.err)
			}
		}
	}
	says("nothing edited", "")
	w.put("image", ".crate/Containerfile", "FROM busybox\nRUN true\n")
	w.put("image", "code.txt", "code-2\n")
	says("the Containerfile edited", "what you changed in .crate/Containerfile is not in the dev image")
	w.in(dir, "git", "checkout", "-q", ".crate/Containerfile")
	says("the edit taken back", "")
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

// keeper is the definition of keep, an app whose dev server serves what its claim holds, under /data, and ok at /ok. env is
// one more entry of its env, or "".
func keeper(claim, env string) string {
	return `apiVersion: v1
kind: Pod
metadata:
  name: keep
spec:
  containers:
    - name: keep
      image: example.invalid/keep:VERSION
      env: [` + env + `]
      livenessProbe: {exec: {command: ["wget", "-qO-", "http://127.0.0.1:8000/ok"]}}
      volumeMounts: [{name: data, mountPath: /data}]
  volumes: [{name: data, persistentVolumeClaim: {claimName: ` + claim + `}}]
`
}

// claims gives the folder's repo the app keep, which claims claim, and commits it.
func (w *one) claims(folder, claim string) {
	w.t.Helper()
	w.put(folder, "keep/app.yaml", keeper(claim, ""))
	w.put(folder, "keep/dev.yaml", "")
	toml, _ := os.ReadFile(w.at(folder + "/crate.toml"))
	w.put(folder, "crate.toml", string(toml)+"[[apps]]\nname = \"keep\"\nfolder = \"keep\"\n"+
		"command = \"mkdir -p /tmp/www; ln -sfn /data /tmp/www/data; echo ok >/tmp/www/ok; trap 'exit 0' TERM; httpd -f -p 8000 -h /tmp/www & wait\"\n")
	w.commit(folder, "an app that claims "+claim)
}

// held is what the claim of the workspace's keep holds at path, or none.
func (w *one) held(dir, path string) string {
	w.t.Helper()
	return w.ok(dir, "run", "sh", "-c", "wget -qO- http://keep:8000/data/"+path+" 2>/dev/null || echo none")
}

// volume says whether podman holds the volume.
func volume(name string) bool { return exec.Command("podman", "volume", "exists", name).Run() == nil }

// Case 10: an app's claim is its workspace's own. Another workspace of the repo finds it empty, a stop and an app made again
// keep it, and it goes at its workspace's end, with nothing of another's. The account's own volume of the claim's name is
// never made.
func TestCase10AClaimIsTheWorkspacesOwnUntilItsEnd(t *testing.T) {
	t.Parallel()
	w := newOne(t, nil)
	w.claims("clone", "kept")
	a, b := w.worktree("a"), w.worktree("b")
	w.ok(a, "up")
	w.in(w.dir, "podman", "exec", w.name+"-a-keep-keep", "sh", "-c", "echo 41 >/data/n")
	if got := w.held(b, "n"); got != "none" {
		t.Errorf("a new workspace finds %q in its claim, which another workspace wrote", got)
	}
	if got := w.held(a, "n"); got != "41" {
		t.Errorf("the workspace finds %q in its claim, not what it wrote", got)
	}
	w.ok(b, "down")
	if volume(w.name+"-b.kept") || !volume(w.name+"-a.kept") {
		t.Errorf("a down of b: expected its claim gone and a's there, got b's %v, a's %v", volume(w.name+"-b.kept"), volume(w.name+"-a.kept"))
	}

	w.idle(a, day)
	w.round(a)
	if _, has := w.only(); running(has) {
		t.Fatalf("it still runs: %q", has)
	}
	if got := w.held(a, "n"); got != "41" {
		t.Errorf("after a stop: %q", got)
	}
	w.put("a", "keep/app.yaml", keeper("kept", "{name: MORE, value: more}"))
	if got := w.held(a, "n"); got != "41" {
		t.Errorf("after its definition changed: %q", got)
	}

	w.ok(a, "down")
	if volume(w.name + "-a.kept") {
		t.Error("its claim is there after its down")
	}
	if volume("kept") {
		t.Error("the account's own volume kept was made")
	}
}
