package main_test

// What crate never does to what is not its own, asked of a stand-in podman that keeps a row for each thing, with real git
// and the built crate. No real podman is near, so each rule was also seen to fail here with the rule taken out.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// standIn keeps its things in a folder per kind, a file of JSON each. A file fail there holds "<the call's first words>" and
// the script to run in its place. Its exec runs the command on the host.
const standIn = `#!/bin/bash
S=$(dirname "$0")/things
echo "$*" >>$S/calls
if [ -s $S/fail ] && [[ "$*" == "$(head -1 $S/fail)"* ]]; then eval "$(tail -n +2 $S/fail)"; fi
rows() { local all=("$S/$1"/*); [ -e "${all[0]}" ] || all=(/dev/null); echo "[$(cat "${all[@]}" | paste -sd,)]"; }
put() { # kind name labels
	local id=$1-$RANDOM$RANDOM
	case $1 in volume) id=; esac
	echo "{\"ID\":\"$id\",\"Name\":\"$2\",\"State\":\"running\",\"Status\":\"Running\",\"Labels\":{$3}}" >"$S/$1/$2"
}
labels() { for a; do case $a in --label=*) a=${a#*=}; echo "\"${a%%=*}\":\"${a#*=}\"" ;; esac; done | paste -sd,; }
take() { # kind reference
	local f; f=$(grep -l -e "\"ID\":\"$2\"" -e "\"Name\":\"$2\"" "$S/$1"/* 2>/dev/null) && rm "$f" && echo "$2"
}
case "$1 $2" in
"pod ps") rows pod ;;
"ps -a") rows container ;;
"volume ls" | "network ls") rows $1 ;;
"volume create" | "network create") put $1 "${!#}" "$(labels "$@")" ;;
"volume rm" | "network rm" | "pod rm") take $1 "${!#}" ;;
"rm -f") take container "${!#}" ;;
"network exists" | "container exists") [ -e $S/$1/$3 ] ;;
"run -d") put container "$4" "$(labels "$@")" ;;
"kube play")
	doc=$(cat)
	pod=$(awk '/^metadata:/ {m = 1} m && $1 == "name:" {print $2; exit}' <<<"$doc")
	for v in $(grep -oE 'name: [a-z0-9-]+, emptyDir' <<<"$doc" | sed 's/name: //; s/,.*//'); do [ -e $S/volume/$v ] || put volume $v; done
	put pod $pod "$(sed -nE 's/^ +(crate\.[a-z]+): "?([^"]*)"?$/"\1":"\2"/p' <<<"$doc" | paste -sd,)"
	;;
"info --format") case $3 in *Remote*) echo false ;; *) echo $S/../run ;; esac ;;
"exec --workdir")
	cd "$3" && shift 3
	while [[ $1 == -* ]]; do [ "$1" != -e ] || shift; shift; done
	shift && exec "$@"
	;;
esac
`

// newStandIn is a world on the stand-in.
func newStandIn(t *testing.T, files map[string]string) *one {
	t.Helper()
	bin := t.TempDir()
	put := func(path, text string) {
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(bin, path)), 0o755))
		must(t, os.WriteFile(filepath.Join(bin, path), []byte(text), 0o755))
	}
	put("podman", standIn)
	put("systemctl", "#!/bin/sh\necho \"$@\" >>$(dirname $0)/things/systemd\n")
	put("systemd-run", "#!/bin/sh\nwhile [ \"$1\" != -- ]; do shift; done; shift; exec \"$@\"\n")
	for _, kind := range []string{"pod", "container", "volume", "network"} {
		must(t, os.MkdirAll(filepath.Join(bin, "things", kind), 0o755))
	}
	all := map[string]string{"setup.sh": "true\n"}
	for path, text := range files {
		all[path] = text
	}
	return newWorld(t, bin+":"+os.Getenv("PATH"), busybox, all)
}

// things is the folder of the stand-in's things.
func (w *one) things() string {
	return filepath.Join(filepath.Dir(strings.SplitN(w.base, ":", 2)[0]+"/."), "things")
}

// kept is each thing the stand-in has, as it is.
func (w *one) kept() (all []string) {
	files, _ := filepath.Glob(w.things() + "/*/*")
	for _, f := range files {
		text, _ := os.ReadFile(f)
		all = append(all, string(text))
	}
	return all
}

// lose takes away all but the volumes, as a restart of the machine and a tidy owner may.
func (w *one) lose() {
	for _, kind := range []string{"pod", "container", "network"} {
		files, _ := filepath.Glob(filepath.Join(w.things(), kind, "*"))
		for _, f := range files {
			must(w.t, os.Remove(f))
		}
	}
}

// relabel edits each row, or all of a kind's.
func (w *one) relabel(kind, from, to string) {
	files, _ := filepath.Glob(filepath.Join(w.things(), kind, "*"))
	for _, f := range files {
		text, _ := os.ReadFile(f)
		must(w.t, os.WriteFile(f, []byte(strings.ReplaceAll(string(text), from, to)), 0o644))
	}
}

func (w *one) fail(call, script string) {
	must(w.t, os.WriteFile(filepath.Join(w.things(), "fail"), []byte(call+"\n"+script), 0o644))
}

// quiet forgets what systemd was asked until now.
func (w *one) quiet() { must(w.t, os.WriteFile(filepath.Join(w.things(), "systemd"), nil, 0o644)) }

// untouched says that nothing has changed since, and that no slice was stopped.
func (w *one) untouched(when string, was []string) {
	w.t.Helper()
	if now := w.kept(); !slices.Equal(now, was) {
		w.t.Errorf("%s: expected\n%s\ngot\n%s", when, strings.Join(was, ""), strings.Join(now, ""))
	}
	said, _ := os.ReadFile(filepath.Join(w.things(), "systemd"))
	if strings.Contains(string(said), "stop") || strings.Contains(string(said), "kill") {
		w.t.Errorf("%s: a slice was stopped:\n%s", when, said)
	}
}

// A workspace's name is of one change. Whoever asks for it from another folder is told, and changes nothing.
func TestANameHasOneOwner(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		do   func(w *one, dir string) // it leaves another folder at dir
		says string
	}{
		"another worktree where it was": {func(w *one, dir string) {
			w.in(w.root, "git", "worktree", "move", dir, w.at("moved"))
			w.in(w.root, "git", "worktree", "add", "-q", "-b", "second", dir)
		}, "folder "},
		"and only its volumes are left": {func(w *one, dir string) {
			w.in(w.root, "git", "worktree", "move", dir, w.at("moved"))
			w.in(w.root, "git", "worktree", "add", "-q", "-b", "second", dir)
			w.put("same", "pod.yaml", strings.ReplaceAll(born, "pgdata", "other")) // it asks for none of them
			w.put("same", "crate.toml", strings.Replace(w.toml("same", 0), "node_modules", "mine", 1))
			w.lose()
		}, "volume "},
		"it is from before there were ids": {func(w *one, dir string) {
			w.relabel("*", `"crate.`, `"old.`)
			must(w.t, os.Remove(w.at("clone/.git/worktrees/same/crate-id")))
		}, "from before crate gave ids"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newStandIn(t, nil)
			dir := w.worktree("same")
			w.ok(dir, "up")
			c.do(w, dir)
			w.quiet()
			was := w.kept()
			for _, verb := range [][]string{{"down"}, {"up"}, {"run", "true"}, {"up", "--attempt"}, {"services"}, {"down"}} {
				w.refused("conflict: ", dir, verb...)
				w.refused(c.says, dir, verb...)
			}
			w.untouched("refused", was)
			if strings.Contains(c.says, "before") {
				w.lose()
				files, _ := filepath.Glob(w.things() + "/volume/*")
				for _, f := range files {
					must(t, os.Remove(f))
				}
			}
		})
	}
}

// What is known by the name alone, a removal takes only when nothing of another change has the name.
func TestARemovalLeavesWhatIsAnothersByName(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	dir := w.worktree("shared")
	w.ok(dir, "up")
	id, _ := w.only()
	other := strings.Repeat("z", 16)
	w.relabel("pod", id, other)
	w.relabel("container", id, other)
	w.relabel("network", id, other)
	name := w.name + "-shared"
	byName := []string{"router/routes/" + name + ".caddy", "state/crate/fetched/" + name + "/layout"}
	for _, path := range byName {
		w.put(filepath.Dir(path), filepath.Base(path), "x")
	}
	must(t, os.MkdirAll(filepath.Join(w.things(), "../run/networks/aardvark-dns"), 0o755))
	dns := filepath.Join(w.things(), "../run/networks/aardvark-dns", name)
	must(t, os.WriteFile(dns, nil, 0o644))
	w.quiet()
	was := slices.DeleteFunc(w.kept(), func(s string) bool { return strings.Contains(s, id) })
	w.refused("conflict: ", dir, "down")
	w.untouched("the down of one of two", was)
	for _, path := range byName {
		if w.crateFile("", path) == "" {
			t.Errorf("%s is gone", path)
		}
	}
	if _, err := os.Stat(dns); err != nil {
		t.Error("the DNS file is gone")
	}
	w.relabel("*", other, id)
	w.ok(dir, "up")
	w.ok(dir, "down")
	for _, path := range byName {
		if w.crateFile("", path) != "" {
			t.Errorf("%s is left by a down", path)
		}
	}
	if _, err := os.Stat(dns); err == nil {
		t.Error("the DNS file is left by a down")
	}
}

// A copy of a folder is a change of its own: it never ends the first, and the first never ends it.
func TestACopyIsAnotherChange(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	w.ok(w.root, "up")
	was := w.kept()
	w.in(w.dir, "cp", "-a", "clone", "copy")
	w.ok(w.at("copy"), "up")
	w.ok(w.at("copy"), "down")
	if now := w.kept(); !slices.Equal(now, was) {
		t.Errorf("a copy, up and down: expected\n%q, got\n%q", was, now)
	}
	// one of a worktree has the git directory of the first
	first := w.worktree("first")
	w.ok(first, "up")
	w.in(w.dir, "cp", "-a", first, w.at("second"))
	was = w.kept()
	for _, verb := range []string{"up", "run true", "down"} {
		w.refused("make a worktree instead", w.at("second"), strings.Fields(verb)...)
	}
	if now := w.kept(); !slices.Equal(now, was) {
		t.Errorf("a copy of a worktree: expected\n%q, got\n%q", was, now)
	}
	// and by the same name
	must(t, os.Mkdir(w.at("y"), 0o755))
	w.in(w.dir, "cp", "-a", "clone", "y/clone")
	w.refused("conflict: ", w.at("y/clone"), "up")
	w.refused("conflict: ", w.at("y/clone"), "down")
	if now := w.kept(); !slices.Equal(now, was) {
		t.Errorf("a copy by the same name: expected\n%q, got\n%q", was, now)
	}
}

// A change with no folder goes after a week in which each round looked and found none, and nobody used it.
func TestAChangeGoesAfterAWeekOfRoundsThatFindNoFolder(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	dir := w.worktree("gone")
	w.ok(dir, "up")
	id, _ := w.only()
	note := "state/crate/changes/" + id
	here := func(when string) {
		t.Helper()
		if !strings.Contains(strings.Join(w.kept(), ""), "volume") && len(w.kept()) < 2 {
			t.Fatalf("%s: its data is gone: %q", when, w.kept())
		}
	}
	// one who uses it is seen by a round, which cannot look then
	w.aged(id, week)
	busy := w.command(dir, "run", "sh", "-c", "touch started; while [ ! -e done ]; do sleep 0.02; done")
	must(t, busy.Start())
	for w.crateFile("gone", "started") == "" {
		time.Sleep(20 * time.Millisecond)
	}
	w.aged(id, week)
	must(t, os.Rename(dir, w.at("away")))
	w.ok(w.dir, "round", "-id", id)
	here("in use")
	if w.crateFile(note, "absent") != "" {
		t.Error("a round that found it in use goes on with its week")
	}
	w.put("away", "done", "")
	must(t, busy.Wait())

	for d := range 10 { // by a clock that is not the machine's, nothing is learned
		w.round(id, time.Duration(d)*24*time.Hour)
	}
	here("rounds of another date")
	if w.crateFile(note, "absent") != "" {
		t.Error("a round of another date was kept as a look")
	}
	w.ok(w.dir, "round", "-id", id)
	w.ok(w.dir, "round", "-id", id)
	here("two looks")
	for name, verb := range map[string]string{"up": "up", "run": "run true", "services": "services"} {
		w.aged(id, week)
		must(t, os.Rename(w.at("away"), dir))
		w.ok(dir, strings.Fields(verb)...)
		must(t, os.Rename(dir, w.at("away")))
		w.ok(w.dir, "round", "-id", id)
		here("a week with a use, by " + name)
	}

	// for each list that podman does not give, a round, an up and a down do nothing
	was := w.kept()
	for _, call := range []string{"pod ps", "ps -a", "volume ls", "network ls"} {
		for _, script := range []string{"exit 125", "exit 0", "echo null; exit 0"} {
			w.aged(id, week)
			w.fail(call, script)
			for at, verb := range map[string]string{w.dir: "round -id " + id, w.at("away"): "up", w.at("away") + "/": "down"} {
				if r := w.crate(at, strings.Fields(verb)...); r.code == 0 {
					t.Errorf("podman %s does %q, and %s passed", call, script, verb)
				}
			}
			w.fail("", "")
			if now := w.kept(); !slices.Equal(now, was) {
				t.Fatalf("podman %s does %q: expected\n%q, got\n%q", call, script, was, now)
			}
		}
	}
	must(t, os.RemoveAll(w.at("away")))
	w.aged(id, week)
	w.ok(w.dir, "round", "-id", id)
	if left := w.kept(); len(left) > 0 {
		t.Errorf("a week of looks leaves %q", left)
	}
}

// A clone that moved is in no list of git's, and its volumes say where it was made. crate knows where it was used last.
func TestAMovedCloneWithOnlyItsVolumesLeftKeepsThem(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	w.ok(w.root, "up")
	id, _ := w.only()
	must(t, os.Rename(w.root, w.at("moved")))
	w.ok(w.at("moved"), "up")
	w.lose()
	w.aged(id, week)
	w.quiet()
	was := w.kept()
	w.ok(w.dir, "round", "-id", id)
	w.untouched("a round", was)
	w.ok(w.at("moved"), "up") // so its end finds it
}

// An attempt is one until its down, and a second up of it changes nothing. One that is refused takes no turn from others.
func TestAnAttemptStaysOneUntilItsDown(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	w.ok(w.root, "up")
	w.refused("an attempt runs in a worktree of its own", w.root, "up", "--attempt")
	if turns, _ := filepath.Glob(w.at("state/crate/slots/attempt/slot-*")); len(turns) > 0 {
		t.Errorf("a refused attempt holds %v", turns)
	}
	person := w.kept()
	dir := w.worktree("try")
	w.ok(dir, "up", "--attempt")
	was := w.kept()
	for _, verb := range []string{"up --attempt", "run true", "up"} {
		w.ok(dir, strings.Fields(verb)...)
		if now := w.kept(); !slices.Equal(now, was) {
			t.Errorf("%s in an attempt: expected\n%q, got\n%q", verb, was, now)
		}
	}
	calls, _ := os.ReadFile(filepath.Join(w.things(), "calls"))
	if n := strings.Count(string(calls), "network create --opt isolate=strict --internal"); n != 1 {
		t.Errorf("expected the one network with no way out, got %d", n)
	}
	w.ok(dir, "down")
	if now := w.kept(); !slices.Equal(now, person) {
		t.Errorf("the down of an attempt: expected\n%q, got\n%q", person, now)
	}
}

// podman makes a volume for an emptyDir, by whatever name, and gives it no label: crate makes it first, so it is found.
func TestAnEmptyDirIsItsChangesWhateverItsName(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, map[string]string{"pod.yaml": strings.ReplaceAll(born, "WORKSPACE-pgdata", "opc-scratch")})
	w.ok(w.root, "up")
	_, has := w.only()
	if !slices.ContainsFunc(has, func(s string) bool { return strings.HasPrefix(s, "volume opc-scratch") }) {
		t.Errorf("its emptyDir is not among its things: %q", has)
	}
	w.ok(w.root, "down")
	if left := w.kept(); len(left) > 0 {
		t.Errorf("down leaves %q", left)
	}
}

// A definition's secret is in no file at any time, so none is left when crate is killed.
func TestASecretIsInNoFile(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, map[string]string{
		"deploy/app.yaml": "apiVersion: v1\nkind: Pod\nmetadata:\n  name: web\nspec:\n  containers:\n    - name: web\n      image: example.invalid/web:VERSION\n",
		"deploy/dev.yaml": "apiVersion: v1\nkind: Secret\nmetadata:\n  name: keys\nstringData:\n  KEY: hush-hush\n",
	})
	w.put("clone", "crate.toml", w.toml("clone", 0)+"[[apps]]\nname = \"web\"\nfolder = \"deploy\"\ncommand = \"true\"\n")
	must(t, os.Mkdir(w.at("tmp"), 0o755))
	w.env = []string{"TMPDIR=" + w.at("tmp"), "PASSED=whisper"}
	w.fail("kube play", `[ "$(cat | grep -c -e hush-hush -e whisper)" = 0 ] && exit 0; grep -rl -e hush-hush -e whisper `+w.at("tmp")+` `+w.at("state")+` >>`+w.at("found")+`; echo asked >>`+w.at("found"))
	w.crate(w.root, "up", "-e", "PASSED")
	if found, _ := os.ReadFile(w.at("found")); strings.TrimSpace(string(found)) != "asked" {
		t.Errorf("while podman made the app, its secrets were in %q", found)
	}
	w.fail("", "")
}
