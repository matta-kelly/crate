package main_test

// What crate never does to what is not its own, asked of a stand-in podman that keeps a row for each thing, with real git
// and the built crate. No real podman is near, so each rule was also seen to fail here with the rule taken out.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
case $(readlink /proc/$$/cwd) in *"(deleted)") exit 1 ;; esac # as podman does
if [ -s $S/fail ] && [[ "$*" == "$(head -1 $S/fail)"* ]]; then eval "$(tail -n +2 $S/fail)"; fi
rows() { # kind and podman's flags
	local all=("$S/$1"/*) label="$*"
	[[ "$*" != *"--filter label="* ]] || { label=${label#*--filter label=} label=${label%% *}; mapfile -t all < <(grep -l "\"${label%%=*}\":\"${label#*=}\"" "${all[@]}" 2>/dev/null); }
	[ -e "${all[0]}" ] || all=(/dev/null)
	[[ "$*" != *" -q"* ]] || { sed 's/.*"Name":"\([^"]*\)".*/\1/' "${all[@]}"; return; }
	echo "[$(cat "${all[@]}" | paste -sd,)]"
}
put() { # kind name labels
	local id=$1-$RANDOM$RANDOM state=running
	case $1 in volume) id=;& network) state=; esac
	echo "{\"ID\":\"$id\",\"Name\":\"$2\",\"State\":\"$state\",\"Status\":\"${state^}\",\"Labels\":{$3}}" >"$S/$1/$2"
}
labels() { for a; do case $a in --label=*) a=${a#*=}; echo "\"${a%%=*}\":\"${a#*=}\"" ;; esac; done | paste -sd,; }
take() { # kind reference
	local f; f=$(grep -l -e "\"ID\":\"$2\"" -e "\"Name\":\"$2\"" "$S/$1"/* 2>/dev/null) # another may take one beside it, and then grep fails
	[ -n "$f" ] && rm "$f" && echo "$2"
}
case "$1 $2" in
"pod ps") rows pod "$@" ;;
"ps -a") rows container "$@" ;;
"volume ls" | "network ls") rows $1 "$@" ;;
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
"secret create") cat >$S/secret-$4 ;;
"secret inspect") cat $S/secret-${!#} ;;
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
		do   func(w *one, first string)
		says string
	}{
		"another folder": {func(w *one, first string) {}, "of the folder "},
		"another folder, with only its volumes left": {func(w *one, first string) {
			w.put("y/same", "pod.yaml", strings.ReplaceAll(born, "pgdata", "other")) // it asks for none of them
			w.put("y/same", "crate.toml", strings.Replace(w.toml("y/same", 0), "node_modules", "mine", 1))
			w.lose()
		}, "the volume "},
		"one that is not there": {func(w *one, first string) { must(w.t, os.Rename(first, w.at("moved"))) }, "crate down "},
		"things of no folder":   {func(w *one, first string) { w.relabel("*", `"crate.`, `"old.`) }, "with no folder's label"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newStandIn(t, nil)
			first := w.worktree("x/same")
			w.in(w.root, "git", "worktree", "add", "-q", "-b", "second", w.at("y/same"))
			dir := w.at("y/same")
			w.ok(first, "up")
			c.do(w, first)
			w.quiet()
			was := w.kept()
			for _, verb := range [][]string{{"down"}, {"up"}, {"run", "true"}, {"run", "--no-setup", "true"}, {"up", "--attempt"}, {"services"}, {"down"}} {
				w.refused("conflict: ", dir, verb...)
				w.refused(c.says, dir, verb...)
			}
			w.untouched("refused", was)
		})
	}
}

// A thing that has the name of one that the folder asks for is in the way, though nothing on it says which workspace's it is.
func TestAThingOfAPartsNameAloneIsAConflict(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	dir := w.worktree("part")
	w.in(w.dir, "podman", "volume", "create", w.name+"-part-pgdata")
	was := w.kept()
	w.refused("the volume "+w.name+"-part-pgdata, with no folder's label", dir, "up")
	w.untouched("refused", was)
}

// A network is in the way of no container: the tools member of a workspace may have the name of another's network.
func TestAConflictIsOfOneKind(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	a, tools := w.worktree("a"), w.worktree("a-tools")
	w.ok(a, "up")
	was := w.kept()
	w.ok(tools, "up")
	w.ok(a, "run", "true")
	w.ok(tools, "run", "true")
	w.ok(tools, "down")
	if now := w.kept(); !slices.Equal(now, was) {
		t.Errorf("the other one, up and down: expected\n%q, got\n%q", was, now)
	}
}

// A volume that the folder no longer asks for is data, and stays until the change's end. A container is not.
func TestUpRemovesNoVolumeThatTheFolderNoLongerAsksFor(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, map[string]string{"pod.yaml": born + "---\n" + strings.NewReplacer("postgres", "more", "pgdata", "moredata").Replace(born)})
	w.ok(w.root, "up")
	w.put("clone", "pod.yaml", born)
	w.ok(w.root, "up")
	kept := strings.Join(w.kept(), "")
	if strings.Contains(kept, "clone-more\"") || !strings.Contains(kept, "clone-moredata\"") {
		t.Errorf("expected the pod gone and its volume kept, got\n%s", kept)
	}
	w.ok(w.root, "down")
	if left := w.kept(); len(left) > 0 {
		t.Errorf("down leaves %q", left)
	}
}

// crate.toml's name changes, and the workspace keeps the one it was made by until its down: no volume is left behind.
func TestAWorkspaceKeepsItsNameUntilItsDown(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	dir := w.worktree("kept")
	w.ok(dir, "up")
	was := w.kept()
	text, _ := os.ReadFile(filepath.Join(dir, "crate.toml"))
	w.put("kept", "crate.toml", strings.Replace(string(text), w.name, w.name+"-new", 1))
	w.ok(dir, "run", "true")
	if now := w.kept(); !slices.Equal(now, was) {
		t.Errorf("a new name in crate.toml: expected\n%q, got\n%q", was, now)
	}
	w.ok(dir, "down")
	w.ok(dir, "up")
	if now := strings.Join(w.kept(), ""); !strings.Contains(now, `"`+w.name+`-new-kept"`) || strings.Contains(now, `"`+w.name+`-kept"`) {
		t.Errorf("after its down and an up it is called\n%s", now)
	}
}

// podman gives the list of all pods to nobody while it stops one. A run whose workspace is as its folder asks for never asks.
func TestARunDoesNotWaitForAnotherWorkspacesStop(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	w.ok(w.root, "up")
	w.fail("pod ps --format", "echo 'it waits for the stop'; exit 1")
	w.ok(w.root, "run", "true")
	w.fail("", "")
}

// A container that runs keeps the folder it began with, so for another folder at its place it is made again.
func TestAContainerIsMadeAgainForAnotherFolderAtItsPlace(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	dir := w.worktree("again")
	w.ok(dir, "up")
	tools := func() string {
		text, _ := os.ReadFile(filepath.Join(w.things(), "container", w.name+"-again-tools"))
		return string(text)
	}
	was := tools()
	w.in(w.dir, "mv", dir, w.at("first")) // it is held, as a container that runs holds it, so its inode is not used again
	w.in(w.dir, "cp", "-a", w.at("first"), dir)
	w.ok(dir, "run", "true")
	if now := tools(); now == was || now == "" {
		t.Errorf("the tools member was %q, and is %q", was, now)
	}
	must(t, os.RemoveAll(w.at("first")))
}

// What is known by the name alone, a removal takes only when nothing of another change has the name.
func TestARemovalLeavesWhatIsAnothersByName(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	dir := w.worktree("shared")
	w.ok(dir, "up")
	id, _ := w.only()
	other := "/another/shared"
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

// podman's DNS server is told when a network's file goes. A podman that was killed can leave it in an outside network that has
// ended, and with no file left it ends too, so the next podman starts one where the names are asked for.
func TestARemovalTellsTheDNSServer(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	dir := w.worktree("dns")
	w.ok(dir, "up")
	folder := filepath.Join(w.things(), "../run/networks/aardvark-dns")
	must(t, os.MkdirAll(folder, 0o755))
	must(t, os.WriteFile(filepath.Join(folder, w.name+"-dns"), nil, 0o644))
	sleep, _ := exec.LookPath("sleep")
	w.in(w.dir, "cp", sleep, w.at("aardvark-dns"))
	var ends []chan error
	for _, prog := range []string{w.at("aardvark-dns"), sleep} { // the second has taken the number of one that ended
		server := exec.Command(prog, "20")
		must(t, server.Start())
		ended := make(chan error, 1)
		go func() { ended <- server.Wait() }()
		defer func() { _ = server.Process.Kill() }()
		must(t, os.WriteFile(filepath.Join(folder, "aardvark.pid"), []byte(fmt.Sprint(server.Process.Pid)), 0o644))
		w.ok(dir, "down")
		ends = append(ends, ended)
		w.ok(dir, "up")
	}
	select {
	case err := <-ends[0]:
		if err == nil || err.Error() != "signal: hangup" {
			t.Errorf("the DNS server ended by %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the DNS server was told nothing")
	}
	select {
	case err := <-ends[1]:
		t.Errorf("another program was told: %v", err)
	default:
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
	// one of a worktree, which has the git directory of the first
	first := w.worktree("first")
	w.ok(first, "up")
	w.in(w.dir, "cp", "-a", first, w.at("second"))
	was = w.kept()
	for _, verb := range []string{"down", "up", "run true", "down"} {
		w.ok(w.at("second"), strings.Fields(verb)...)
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
	w.round(id)
	here("in use")
	if w.crateFile(note(id), "absent") != "" {
		t.Error("a round that found it in use goes on with its week")
	}
	w.put("away", "done", "")
	must(t, busy.Wait())

	at := func(d time.Duration) string { return time.Now().Add(d).Format(time.RFC3339) }
	w.ok(w.dir, "round", "-at", at(week), id)
	if w.crateFile(note(id), "absent") != "" {
		t.Error("a round of another date was kept as a look")
	}
	w.aged(id, week)
	before := w.kept()
	w.quiet()
	if said := w.ok(w.dir, "round", "-at", at(0), id); !strings.Contains(said, ": remove.") {
		t.Errorf("a round of a date says %q", said)
	}
	w.untouched("a round of a date", before)
	must(t, os.Remove(filepath.Join(w.dir, note(id), "absent")))
	w.round(id)
	w.round(id)
	here("two looks")
	for name, verb := range map[string]string{"up": "up", "run": "run true", "services": "services"} {
		w.aged(id, week)
		must(t, os.Rename(w.at("away"), dir))
		w.ok(dir, strings.Fields(verb)...)
		must(t, os.Rename(dir, w.at("away")))
		w.round(id)
		here("a week with a use, by " + name)
	}

	// for each list that podman does not give, a round, an up and a down do nothing
	was := w.kept()
	for _, call := range []string{"pod ps", "ps -a", "volume ls", "network ls"} {
		for _, script := range []string{"exit 125", "exit 0", "echo null; exit 0"} {
			w.aged(id, week)
			w.fail(call, script)
			for _, verb := range []string{"round " + id, "down " + id} {
				if r := w.crate(w.dir, strings.Fields(verb)...); r.code == 0 {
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
	// a list that fails once the containers are gone: what is left is not known, so the change is not forgotten
	w.fail("volume ls", `[ -n "$(ls $S/pod)" ] || exit 125`)
	if r := w.crate(w.dir, "round", "-act", id); r.code == 0 || w.crateFile(note(id), "name") == "" {
		t.Errorf("a removal that could not look again: exit %d, and its notes %q", r.code, w.crateFile(note(id), "name"))
	}
	w.fail("", "")
	w.aged(id, week)
	w.round(id)
	if left := w.kept(); len(left) > 0 {
		t.Errorf("a week of looks leaves %q", left)
	}
}

// What a round saw before it was alone in a change is old: the change may have ended since.
func TestARoundReadsTheChangeAgainOnceItIsAlone(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	dir := w.worktree("old")
	w.ok(dir, "up")
	w.idle(dir, day)
	w.fail("network ls", `echo "[$(cat $S/network/*)]"; sleep 0.5; rm -f $S/{pod,container,volume,network}/* $S/fail; exit 0`)
	must(t, os.WriteFile(filepath.Join(w.things(), "calls"), nil, 0o644))
	w.round(dir)
	calls, _ := os.ReadFile(filepath.Join(w.things(), "calls"))
	if strings.Contains(string(calls), "stop") {
		t.Errorf("it stops what is gone:\n%s", calls)
	}
}

// A land ends the folder and its data only when the folder holds just what landed, by what is read after the wait.
func TestALandKeepsWhatCameWhileItWaited(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		while string // done in the folder while the land waits
		stop  string // done when its containers stop
		holds string // why it is kept, "" when it goes
	}{
		"nothing":            {"true", "", ""},
		"an ignored file":    {"mkdir -p build; echo x >build/out", "", ""},
		"a commit":           {"echo x >>code.txt; git commit -qam later", "", "is what landed"},
		"an edit":            {"echo x >>code.txt", "", "code.txt"},
		"a new file":         {"echo x >new.txt", "", "new.txt"},
		"a file of settings": {"echo x >.env", "", ".env"},
		"a file as it stops": {"true", "echo x >new.txt", "new.txt"},
		"a rebase begun":     {"mkdir $(git rev-parse --git-dir)/rebase-merge", "", "rebase-merge"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newStandIn(t, nil)
			w.queue()
			dir := w.worktree("land")
			w.ok(dir, "up")
			was := w.kept()
			w.put("land", "code.txt", "code-2\n")
			lost := w.commit("land", "two")
			w.in(dir, "git", "commit", "-q", "--amend", "-m", "two again")
			sent := w.in(dir, "git", "rev-parse", "HEAD")
			if c.stop != "" {
				w.fail("pod stop", "(cd "+dir+"; "+c.stop+")")
			}
			said := w.land(dir, func() { w.in(dir, "bash", "-ec", c.while) })
			if c.holds == "" {
				if left := w.kept(); len(left) > 0 || w.crateFile("", "land") != "" || strings.Contains(w.in(w.root, "git", "branch"), "land") {
					t.Errorf("a landed folder leaves %q\n%s", left, said)
				}
				if got := w.in(w.root, "git", "for-each-ref", "--format=%(objectname)", "refs/crate/left/"); got != lost {
					t.Errorf("the commit that an amend left is %s, and the repo keeps %q", lost, got)
				}
				return
			}
			if now := w.kept(); !slices.Equal(now, was) || !strings.Contains(said, c.holds) || w.crateFile("land", "crate.toml") == "" {
				t.Errorf("expected it kept for %q, got\n%q\n%s", c.holds, now, said)
			}
			if name == "a commit" && w.in(dir, "git", "log", "-1", "--format=%s %P") != "later "+sent {
				t.Error("the commit made while it waited is off its branch")
			}
			w.in(dir, "bash", "-ec", "rm -rf $(git rev-parse --git-dir)/rebase-merge")
		})
	}
	// a main clone never goes, nor does a commit made in it while it waited
	w := newStandIn(t, nil)
	w.queue()
	w.ok(w.root, "up")
	was := w.kept()
	w.put("clone", "code.txt", "code-2\n")
	sent := w.commit("clone", "two")
	said := w.land(w.root, func() { w.in(w.root, "git", "commit", "-q", "--allow-empty", "-m", "later") })
	if got := w.in(w.root, "git", "log", "-1", "--format=%s %P"); got != "later "+sent {
		t.Errorf("the main clone is at %q\n%s", got, said)
	}
	w.land(w.root, func() {})
	if now := w.kept(); !slices.Equal(now, was) || w.crateFile("clone", "crate.toml") == "" {
		t.Errorf("a main clone that landed: expected\n%q, got\n%q", was, now)
	}
}

// A branch's name can hold what a workspace's cannot, such as a version's dots: it runs, lands and leaves nothing all the same.
func TestAFolderWithDotsInItsNameRunsAndGoesWhenItLands(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	w.queue()
	dir := w.worktree("tofu-1.13.12")
	w.ok(dir, "up")
	w.put("tofu-1.13.12", "code.txt", "code-2\n")
	w.commit("tofu-1.13.12", "two")
	said := w.land(dir, func() {})
	if _, err := os.Stat(dir); !os.IsNotExist(err) || !strings.Contains(said, "tofu-1.13.12 removed, with its workspace and branch") {
		t.Errorf("expected the folder and its workspace gone (%v), got\n%s", err, said)
	}
	if left := w.kept(); len(left) != 0 {
		t.Errorf("expected nothing left, got %q", left)
	}
}

// A land says that a workspace is removed only when all of it was read back as gone. What another crate made in its name is in
// the way as for up: the change lands, and its folder stays.
func TestALandSaysOnlyWhatIsSo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		do    func(w *one, dir string)
		stays bool // the folder
		says  []string
	}{
		"all of it goes": {func(w *one, dir string) {}, false, []string{"land removed, with its workspace and branch land;"}},
		"a workspace from before crate gave labels": {func(w *one, dir string) { w.relabel("*", `"crate.`, `"old.`) }, true, []string{"land kept: conflict: ", "with no folder's label"}},
		"what a crate before labels left of one": {func(w *one, dir string) {
			w.relabel("*", `"crate.`, `"old.`)
			for _, gone := range []string{"container/" + w.name + "-land-tools", "network/" + w.name + "-land"} {
				must(w.t, os.Remove(filepath.Join(w.things(), gone)))
			}
		}, true, []string{"land kept: conflict: ", "the pod ", "the volume "}},
		"a network that is there after its removal": {func(w *one, dir string) { w.fail("network rm", "exit 0") }, false, []string{"land is gone, and not all that ran for it", "the network ", "crate down "}},
		"a branch that is elsewhere": {func(w *one, dir string) {
			w.in(dir, "git", "checkout", "-q", "--detach")
			w.in(w.root, "git", "branch", "-q", "-f", "land", "main")
		}, false, []string{"land removed, with its workspace;"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newStandIn(t, nil)
			w.queue()
			dir := w.worktree("land")
			w.ok(dir, "up")
			w.put("land", "code.txt", "code-2\n")
			sent := w.commit("land", "two")
			c.do(w, dir)
			was := w.kept()
			said := w.land(dir, func() {})
			for _, want := range c.says {
				if !strings.Contains(said, want) {
					t.Errorf("expected it to say %q", want)
				}
			}
			if strings.Contains(said, "land removed") != strings.Contains(c.says[0], "land removed") {
				t.Error("what it says is removed is not so")
			}
			if w.in(w.root, "git", "rev-parse", "main") != sent {
				t.Error("main has not moved")
			}
			if (w.crateFile("land", "crate.toml") != "") != c.stays {
				t.Error("the folder is not as expected")
			}
			if c.stays && !slices.Equal(w.kept(), was) {
				t.Errorf("expected\n%q kept, got\n%q", was, w.kept())
			}
			if t.Failed() {
				t.Log(said)
			}
			w.fail("", "")
			w.relabel("*", `"old.`, `"crate.`)
		})
	}
}

// text is what a file of this world holds, "" for none.
func (w *one) text(path string) string {
	text, _ := os.ReadFile(w.at(path))
	return string(text)
}

// onServer has the server's main hold the folder's commit, landed on top of what main had, and says so when it is to.
func (w *one) onServer(folder string, says bool) {
	w.in(w.at(folder), "bash", "-ec", `git fetch -q server main; new=$(git rev-parse HEAD) as=$(git commit-tree -p FETCH_HEAD -m landed $(git merge-tree --write-tree FETCH_HEAD HEAD))
git push -q server $as:main; ! `+fmt.Sprint(says)+` || git push -q -f server $as:refs/landed/$new`)
}

// A land takes the answer to its own commit, now: not the one of a landing that was reverted, and not none for one that landed.
func TestALandTakesTheAnswerToItself(t *testing.T) {
	t.Parallel()
	begin := func(t *testing.T) (w *one, dir string) {
		t.Parallel()
		w = newStandIn(t, nil)
		w.queue()
		dir = w.worktree("land")
		w.ok(dir, "up")
		w.put("clone", "other.txt", "x") // so main is not where the change began
		w.commit("clone", "other")
		w.in(w.root, "git", "push", "-q", "server", "main")
		w.put("land", "code.txt", "code-2\n")
		w.commit("land", "two")
		return w, dir
	}
	ended := func(w *one, said string) {
		w.t.Helper()
		if left := w.kept(); len(left) > 0 || w.crateFile("land", "crate.toml") != "" || strings.Contains(said, "did not land") {
			w.t.Errorf("it landed, and leaves %q\n%s", left, said)
		}
	}
	t.Run("one that landed, was reverted, and is refused", func(t *testing.T) {
		w, dir := begin(t)
		w.onServer("land", true)
		w.in(w.root, "bash", "-ec", "git pull -q server main; git revert --no-edit HEAD >/dev/null; git push -q server main")
		was := w.kept()
		w.put(".", "reject", "")
		w.refused("did not land", dir, "land")
		if now := w.kept(); !slices.Equal(now, was) || w.text("land/code.txt") != "code-2\n" {
			t.Errorf("expected it kept, got %q", now)
		}
		must(t, os.Remove(w.at("reject")))
		ended(w, w.land(dir, func() {}))
		if got := w.in(w.at("server.git"), "git", "show", "main:code.txt"); got != "code-2" {
			t.Errorf("main has %q", got)
		}
	})
	t.Run("one whose crate died after it landed", func(t *testing.T) {
		w, dir := begin(t)
		w.onServer("land", true)
		ended(w, w.ok(dir, "land"))
	})
	t.Run("one that landed as it is, whose crate died", func(t *testing.T) {
		w, dir := begin(t)
		w.in(dir, "bash", "-ec", "git fetch -q server main; git rebase -q FETCH_HEAD; git push -q server HEAD:main HEAD:refs/landed/$(git rev-parse HEAD)")
		fresh := w.at("fresh") // a new worktree at a commit that landed has landed nothing
		w.in(dir, "git", "worktree", "add", "-q", "-b", "fresh", fresh)
		w.refused("nothing that server/main lacks", fresh, "land")
		ended(w, w.ok(dir, "land"))
	})
	t.Run("two at once", func(t *testing.T) {
		w, dir := begin(t)
		second := w.command(dir, "land")
		var out strings.Builder
		second.Stdout, second.Stderr = &out, &out
		said := w.land(dir, func() {
			must(t, second.Start())
			time.Sleep(500 * time.Millisecond)
		})
		if err := second.Wait(); err != nil {
			t.Errorf("the second: %v", err)
		}
		ended(w, said+out.String())
		if !strings.Contains(out.String(), "waiting for its verdict") {
			t.Errorf("the second waits, and says\n%s", out.String())
		}
	})
	for name, lost := range map[string]string{
		"a push that is lost":                    "exit 128",
		"a push that is lost, and then a server": "touch " + "DOWN; (sleep 1; rm DOWN) & exit 128",
	} {
		t.Run(name, func(t *testing.T) {
			w, dir := begin(t)
			git, _ := exec.LookPath("git")
			down := w.at("down")
			w.put("bin", "git", "#!/bin/bash\ncase \" $* \" in\n*' push '*) setsid "+git+" \"$@\" >/dev/null 2>&1 &\n\twhile [ ! -e "+w.at("waiting")+" ]; do sleep 0.02; done; "+
				strings.ReplaceAll(lost, "DOWN", down)+" ;;\n*' ls-remote '*) [ ! -e "+down+" ] || exit 128 ;;\nesac\nexec "+git+" \"$@\"\n")
			must(t, os.Chmod(w.at("bin/git"), 0o755))
			w.path = w.at("bin") + ":" + w.base
			ended(w, w.land(dir, func() { time.Sleep(300 * time.Millisecond) }))
		})
	}
}

// A landing writes over no file that git ignores: neither in the main clone, nor in a folder that is kept.
func TestALandWritesOverNoIgnoredFile(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, map[string]string{".gitignore": "node_modules\n.env\nbuild\nlocal.conf\n"})
	w.queue()
	dir, other := w.worktree("land"), w.worktree("other")
	w.put("land", "code.txt", "code-2\n")
	w.commit("land", "two")
	w.put("other", "local.conf", "all have it\n")
	w.in(other, "git", "add", "-f", "local.conf")
	w.commit("other", "tracks local.conf")
	w.onServer("other", true)
	for _, folder := range []string{"clone", "land"} {
		w.put(folder, "local.conf", "mine\n")
	}
	w.put("land", "notes.txt", "so that it is kept\n")
	head := w.in(w.root, "git", "rev-parse", "HEAD")
	said := w.land(dir, func() {})
	for _, folder := range []string{"clone", "land"} {
		if got := w.text(folder + "/local.conf"); got != "mine\n" {
			t.Errorf("%s: its ignored file holds %q", folder, got)
		}
	}
	if strings.Count(said, "\tlocal.conf") != 2 || w.in(w.root, "git", "rev-parse", "HEAD") != head || w.in(dir, "git", "log", "-1", "--format=%s") != "two" {
		t.Errorf("expected neither moved, and why, got\n%s", said)
	}
	must(t, os.Remove(w.at("clone/local.conf")))
	must(t, os.Remove(w.at("land/local.conf")))
	w.ok(dir, "land")
	for _, folder := range []string{"clone", "land"} {
		if got := w.text(folder + "/local.conf"); got != "all have it\n" {
			t.Errorf("%s: with nothing in the way, it is not moved: %q", folder, got)
		}
	}
	if w.crateFile("land", "notes.txt") == "" {
		t.Error("the move took a new file")
	}
}

// A land does nothing to a workspace it cannot see: a podman that does not answer.
func TestALandKeepsWhatItCannotSee(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	w.queue()
	dir := w.worktree("land")
	w.ok(dir, "up")
	was := w.kept()
	w.put("land", "code.txt", "code-2\n")
	w.commit("land", "two")
	w.fail("pod ps", "exit 125")
	said := w.land(dir, func() {})
	w.fail("", "")
	if now := w.kept(); !slices.Equal(now, was) || w.crateFile("land", "crate.toml") == "" || !strings.Contains(said, "kept: ") {
		t.Errorf("expected it kept, got\n%q\n%s", now, said)
	}
	copied := w.at("copy") // the git directory of a copy is the first one's
	w.in(w.dir, "cp", "-a", dir, copied)
	w.refused("git has this worktree at "+dir, copied, "land")
}

// A path that crate cannot read back as it is, is no workspace: what it would do to it, it might do to another folder.
func TestAFolderWhosePathDoesNotReadBackIsRefused(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	for _, name := range []string{"odd ", "odd\n"} {
		dir := w.at(name)
		w.in(w.root, "git", "worktree", "add", "-q", "--detach", dir)
		w.refused("does not read back", dir, "up")
	}
	if made := w.kept(); len(made) > 0 {
		t.Errorf("it made %q", made)
	}
}

// Two workspaces never have a secret of one name, however their names, their apps' and their secrets' run together.
func TestNoTwoWorkspacesShareASecret(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	seen := map[string]string{}
	for folder, own := range map[string][2]string{"a": {"b", "c-d"}, "a-b": {"c", "d"}} {
		dir := w.worktree(folder)
		w.put(folder, "deploy/app.yaml", "apiVersion: v1\nkind: Pod\nmetadata:\n  name: "+own[0]+"\nspec:\n  containers:\n    - name: "+own[0]+"\n      image: example.invalid/web:VERSION\n")
		w.put(folder, "deploy/dev.yaml", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: "+own[1]+"\nstringData:\n  KEY: x\n")
		w.put(folder, "crate.toml", w.toml("clone", 0)+"[[apps]]\nname = \""+own[0]+"\"\nfolder = \"deploy\"\ncommand = \"true\"\n")
		w.ok(dir, "up")
		secret := w.text(note(dir) + "/secrets")
		if secret == "" || seen[secret] != "" {
			t.Errorf("%s has the secret %q, and so has %q", folder, secret, seen[secret])
		}
		seen[secret] = folder
	}
}

// status says in one table what each workspace is and what the timer does next, and what it cannot tell. It changes nothing.
func TestStatusSaysWhatIsThereAndWhatComesNext(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	for _, name := range []string{"level", "edited", "old", "stopped", "gone", "off/disk", "busy"} {
		w.ok(w.worktree(name), "up")
	}
	w.idle(w.at("level"), 20*time.Hour+time.Minute)
	w.put("edited", "package-lock.json", "lock-2\n")
	w.idle(w.at("old"), day)
	for _, thing := range []string{"pod/stopped-postgres", "container/stopped-tools", "pod/gone-postgres", "container/gone-tools"} {
		kind, name, _ := strings.Cut(thing, "/")
		file := filepath.Join(w.things(), kind, w.name+"-"+name)
		row, err := os.ReadFile(file)
		must(t, err)
		must(t, os.WriteFile(file, []byte(strings.NewReplacer(`"running"`, `"exited"`, `"Running"`, `"Exited"`).Replace(string(row))), 0o644))
	}
	must(t, os.RemoveAll(w.at("gone")))
	w.aged(w.at("gone"), 5*24*time.Hour)
	must(t, os.Rename(w.at("off"), w.at("away")))
	w.in(w.dir, "podman", "volume", "create", "nobodys")
	busy := w.command(w.at("busy"), "run", "sh", "-c", "touch started; while [ ! -e done ]; do sleep 0.02; done")
	must(t, busy.Start())
	for w.crateFile("busy", "started") == "" {
		time.Sleep(20 * time.Millisecond)
	}
	w.quiet()
	was := w.kept()
	said := w.ok(w.dir, "status")
	w.untouched("status", was)
	for _, want := range []string{
		`level +running +yes +20h ago +stops in 3h +/\S+/level`,
		`edited +running +no +0m ago +stops in 23h +/\S+/edited`,
		`old +running +yes +25h ago +stops now +/\S+/old`,
		`stopped +stopped +no +0m ago +- +/\S+/stopped`,
		`gone +stopped +- +- +is removed in 47h +/\S+/gone \(gone\)`,
		`disk +running +- +- +not known +/\S+/off/disk \(not known\)`,
		`busy +in use +yes +0m ago +stops in 23h +/\S+/busy`,
		`  ` + w.name + `-busy: in it now: crate run sh -c touch started; .* \(pid \d+\)`,
		`  ` + w.name + `-disk: .*`,
		`1 things with no owner, which crate never touches:\n  volume +1: nobodys`,
	} {
		if !regexp.MustCompile(want).MatchString(said) {
			t.Errorf("expected %q", want)
		}
	}
	if t.Failed() {
		t.Log(said)
	}

	// who waits says for what, while it waits
	down := w.command(w.at("busy"), "down")
	says, _ := down.StderrPipe()
	must(t, down.Start())
	line, _ := bufio.NewReader(says).ReadString('\n')
	if !strings.Contains(line, w.name+"-busy waits for crate run sh -c") {
		t.Errorf("a down beside a run says %q", line)
	}
	w.put("busy", "done", "")
	must(t, busy.Wait())
	must(t, down.Wait())
	must(t, os.Rename(w.at("away"), w.at("off")))
}

// up and run say each step as it begins, so a long one is known while it runs. What is done already is not said.
func TestEachStepIsSaidAsItBegins(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, map[string]string{"setup.sh": "touch began; while [ ! -e build/go ]; do sleep 0.02; done\n", ".gitignore": "node_modules\nbuild\nbegan\n"})
	for _, verb := range [][]string{{"up"}, {"run", "true"}} {
		dir := w.worktree(verb[0])
		w.fail("image exists", "exit 1")
		said, err := os.Create(w.at(verb[0] + ".said"))
		must(t, err)
		cmd := w.command(dir, verb...)
		cmd.Stderr = said
		must(t, cmd.Start())
		for range 500 {
			if time.Sleep(20 * time.Millisecond); w.crateFile(verb[0], "began") != "" {
				break
			}
		}
		text := w.text(verb[0] + ".said")
		for _, want := range []string{"is not on this machine, so crate pulls it", "crate: services starts", "crate: tools starts", "crate: setup starts"} {
			if _, after, is := strings.Cut(text, want); !is {
				t.Errorf("in setup, crate %v has not said %q:\n%s", verb, want, text)
			} else {
				text = after
			}
		}
		w.put(verb[0], "build/go", "")
		must(t, cmd.Wait())
		w.fail("", "")
		if r := w.crate(dir, "run", "true"); r.code != 0 || r.err != "" {
			t.Errorf("a run with all done says\n%s", r.err)
		}
	}
}

// The apps start side by side: each play here waits until the other's has begun. What one of them fails at is said beside
// what the other does, and the workspace is not whole until both are.
func TestTheAppsStartSideBySide(t *testing.T) {
	t.Parallel()
	pod := func(name string) string {
		return "apiVersion: v1\nkind: Pod\nmetadata:\n  name: " + name + "\nspec:\n  containers:\n    - name: main\n      image: example.invalid/" + name + ":VERSION\n"
	}
	w := newStandIn(t, map[string]string{"one/app.yaml": pod("one"), "one/dev.yaml": "", "two/app.yaml": pod("two"), "two/dev.yaml": ""})
	apps := ""
	for _, name := range []string{"one", "two"} {
		apps += "[[apps]]\nname = \"" + name + "\"\nfolder = \"" + name + "\"\ncommand = \"true\"\n"
	}
	w.put("clone", "crate.toml", w.toml("clone", 0)+apps)
	w.ok(w.root, "run", "--no-setup", "true") // the service plays alone
	const meet = `touch $S/play-$$; for i in $(seq 300); do [ $(ls $S/play-* | wc -l) -lt 2 ] || break; sleep 0.02; done; [ $(ls $S/play-* | wc -l) = 2 ] || exit 1`
	w.fail("kube play", meet+`; if grep -q 'name: .*-two$' <<<"$(tee $S/doc-$$)"; then echo "two fell over"; exit 1; fi; exec <$S/doc-$$`)
	if r := w.crate(w.root, "up"); r.code == 0 || !strings.Contains(r.err, "two fell over") {
		t.Errorf("an app that fails beside one that starts: exit %d\n%s", r.code, r.err)
	}
	if !strings.Contains(strings.Join(w.kept(), ""), w.name+"-clone-one") {
		t.Errorf("the other app did not start: %q", w.kept())
	}
	if w.text(note(w.root)+"/whole") != "" {
		t.Error("the workspace says that it is whole, and an app of it is half made")
	}
	left, _ := filepath.Glob(w.things() + "/play-*")
	for _, f := range left {
		must(t, os.Remove(f))
	}
	w.fail("kube play", `case "$*" in *postgres*) ;; *) `+meet+` ;; esac`)
	w.ok(w.root, "up")
	w.fail("", "")
	if said := w.ok(w.root, "status", w.root); !regexp.MustCompile(`running +yes`).MatchString(said) {
		t.Errorf("after an up that passed, status says\n%s", said)
	}
}

// What an app started with is what is noted of it: an edit that came and went while it started is not in the folder, and may be
// in the app.
func TestAnEditTakenBackWhileTheAppStartsIsSeen(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, map[string]string{"web/main": "one\n", "web/dev.yaml": "",
		"web/app.yaml": "apiVersion: v1\nkind: Pod\nmetadata:\n  name: web\nspec:\n  containers:\n    - name: main\n      image: example.invalid/web:VERSION\n"})
	w.put("clone", "crate.toml", w.toml("clone", 0)+"[[apps]]\nname = \"web\"\nfolder = \"web\"\ncommand = \"true\"\n")
	w.ok(w.root, "run", "--no-setup", "true")
	code := w.at("clone/web/main")
	w.fail("kube play", "echo two >"+code+"; sleep 0.05; echo one >"+code)
	w.ok(w.root, "up")
	w.fail("", "")
	level := func(want string) {
		t.Helper()
		if said := w.ok(w.root, "status", w.root); !regexp.MustCompile("running +" + want + " ").MatchString(said) {
			t.Errorf("expected level %s, status says\n%s", want, said)
		}
	}
	level("no")
	w.ok(w.root, "run", "true")
	level("yes")
}

// Without -act, a round says what it would do, and changes nothing, its own notes neither. status says whether rounds act here.
func TestARoundOnlySaysUntilItIsToldToAct(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	old, gone := w.worktree("old"), w.worktree("gone")
	w.ok(old, "up")
	w.ok(gone, "up")
	w.idle(old, day)
	must(t, os.RemoveAll(gone))
	w.aged(gone, week)
	w.quiet()
	was, absent := w.kept(), w.text(note(gone)+"/absent")
	for _, args := range [][]string{{"round"}, {"round", "-act", "-at", time.Now().Add(time.Hour).Format(time.RFC3339)}} {
		said := w.ok(w.dir, args...)
		if !strings.Contains(said, "only lists") || !strings.Contains(said, ": stop.") || !strings.Contains(said, ": remove.") {
			t.Errorf("crate %v says\n%s", args, said)
		}
		w.untouched("a round that only says", was)
		if w.text(note(gone)+"/absent") != absent {
			t.Error("it wrote a note")
		}
	}
	const none = "nothing stops or goes by itself"
	w.ok(w.dir, "round", "-act", w.root) // of one folder
	if said := w.ok(w.dir, "status"); !strings.Contains(said, none) {
		t.Errorf("with no round that acts, status says\n%s", said)
	}
	if said := w.ok(w.dir, "round", "-act"); strings.Contains(said, "only lists") || strings.Contains(strings.Join(w.kept(), ""), "gone") {
		t.Errorf("a round that acts says\n%s, and leaves %q", said, w.kept())
	}
	if said := w.ok(w.dir, "status"); strings.Contains(said, none) {
		t.Errorf("beside a round that acts, status says\n%s", said)
	}
	w.put(".", "machine.toml", counts+"[round]\nact = true\n")
	w.refused("does not know the key round", w.root, "up")
	must(t, os.Remove(w.at("machine.toml")))
}

// An attempt that waits for its turn says so at once.
func TestAnAttemptThatWaitsForItsTurnSaysSo(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	first, second := w.worktree("first"), w.worktree("second")
	w.ok(first, "up", "--attempt")
	up := w.command(second, "up", "--attempt")
	says, _ := up.StderrPipe()
	must(t, up.Start())
	line, _ := bufio.NewReader(says).ReadString('\n')
	if !strings.Contains(line, "waits for its turn") {
		t.Errorf("it says %q", line)
	}
	go func() { _, _ = io.Copy(io.Discard, says) }()
	w.fail("network ls -q", "exit 125") // whether the first one's network is there is not known now, so it keeps its place
	w.lose()
	time.Sleep(time.Second)
	if now := w.kept(); strings.Contains(strings.Join(now, ""), "second") {
		t.Errorf("the second did not wait: %q", now)
	}
	w.fail("", "")
	must(t, up.Wait())
}

// An attempt is one until its down, and a second up of it changes nothing. One that is refused takes no turn from others.
func TestAnAttemptStaysOneUntilItsDown(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	w.ok(w.root, "up")
	w.refused("an attempt runs in a worktree of its own", w.root, "up", "--attempt")
	person := w.kept()
	dir := w.worktree("try")
	w.ok(dir, "up", "--attempt") // there is one place, and the refused one has not taken it
	was := w.kept()
	for _, verb := range []string{"up --attempt", "run true", "up"} {
		if said := w.crate(dir, strings.Fields(verb)...).err; strings.Contains(said, "is an attempt, with no way out") == strings.Contains(verb, "attempt") {
			t.Errorf("%s in an attempt says %q", verb, said)
		}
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
	other := w.worktree("other")
	w.ok(other, "up")
	for folder, has := range w.all() {
		if !slices.ContainsFunc(has, func(s string) bool {
			return strings.HasPrefix(s, "volume "+w.name+"-"+filepath.Base(folder)+"-opc-scratch ")
		}) {
			t.Errorf("its emptyDir is not among the things of %s: %q", folder, has)
		}
	}
	w.ok(other, "down")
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

// Where the queue runs, status and round leave a check that lives as it is, and round ends what a killed one left, but its
// base. The check here is a workspace with a check's notes, and it lives for as long as a command holds its name.
func TestARoundEndsOnlyWhatAKilledCheckLeft(t *testing.T) {
	t.Parallel()
	w := newStandIn(t, nil)
	dir := w.worktree("check")
	w.ok(dir, "up")
	run := w.command(dir, "run", "sh", "-c", "mkdir -p build; touch build/started; while [ ! -e build/done ]; do sleep 0.02; done")
	must(t, run.Start())
	for w.crateFile("check", "build/started") == "" {
		time.Sleep(20 * time.Millisecond)
	}
	base := w.name + "-check-node-modules"
	w.put("state", filepath.Join("crate/changes", filepath.Base(note(dir)), "kind"), "check")
	w.put("state", filepath.Join("crate/changes", filepath.Base(note(dir)), "bases"), "key "+base)
	w.idle(dir, day)
	w.quiet()
	was := w.kept()
	says := func(verb, want string) {
		t.Helper()
		if said := w.ok(w.dir, strings.Fields(verb)...); !regexp.MustCompile(want).MatchString(said) {
			t.Errorf("%s: expected %q in\n%s", verb, want, said)
		}
	}
	says("status", `check +in use +- +\d+h ago +- +/\S+/check`)
	says("round -act", `left for the next round`)
	w.untouched("a round beside a check", was)

	w.put("check", "build/done", "")
	must(t, run.Wait())
	says("status", `check +running +- +\d+\w ago +is removed now +/\S+/check`)
	says("round -act", `: remove\. it is what a check that was killed left`)
	says("status", `check +stopped +- +\d+\w ago +- +/\S+/check`)
	says("round -act", `: nothing\.`)
	if left := w.kept(); len(left) != 1 || !strings.Contains(left[0], base) {
		t.Errorf("expected its base alone, got %q", left)
	}
	if must(t, os.RemoveAll(dir)); true { // the repo left this machine
		w.aged(dir, week)
	}
	says("round -act", `: remove\.`)
	if left := w.kept(); len(left) > 0 {
		t.Errorf("a week after its folder went: %q", left)
	}
}
