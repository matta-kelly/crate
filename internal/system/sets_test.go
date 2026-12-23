package system_test

// The test sets. A test run makes sets of podman objects: containers, pods, volumes, networks and secrets named
// cratetest-<pid>-<n>... (and cratetest-router-<pid>-<n>, crate-test-<pid>-<n>-<kind>), and systemd slices
// crate-test-<pid>... Their <pid> is the run's owner. A run that is killed leaves them behind, so:
//   - every exit path of a run removes its own sets: the end of the tests (a pass or a fail), TERM, INT and HUP, and
//     the go test timeout, a little before it panics (cleanOwn)
//   - a run begins by removing the sets of owners that are dead (sweepDead). SIGKILL and a crash take the first
//     way out of reach, and this one takes what they left
//
// Whose set it is: each run puts a marker on the machine at its start, a volume cratetest-<pid>-owner with the label
// crate.test.owner=<pid>:<start time of the process>. A set is its owner's while a process with that pid is alive AND
// its start time is the marker's: a pid that was reused by another process has another start time, so it is never
// taken for the owner. A set with no marker (made before the label existed) is judged by its objects: an object is a
// live owner's only if its pid is alive and the object was made after that process started. An object older than the
// process that now holds the pid was made by a process that is gone. An object whose age is not known is a live
// owner's, so the sweep never removes what it cannot tell.

import (
	"encoding/json"
	"flag"

	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const ownerLabel = "crate.test.owner"

// setName is the name of a test object, and its owner's pid.
var setName = regexp.MustCompile(`^crate-?test-(?:router-)?([0-9]+)-`)

// slack is how far apart the object's time and the process's can be before the sweep believes them: the process's start
// time is the boot time (to the second) and the ticks since.
const slack = 2 * time.Second

// startOf is the start of a process: its start time in ticks since boot (the owner's identity, as /proc/<pid>/stat
// has it) and as a time. ok is false for a pid with no process.
type startOf func(pid int) (ticks string, at time.Time, ok bool)

// procStart reads /proc/<pid>/stat.
func procStart(pid int) (string, time.Time, bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", time.Time{}, false
	}
	s := string(data)
	fields := strings.Fields(s[strings.LastIndex(s, ")")+1:]) // after the command's name, which may hold spaces
	if len(fields) < 20 {
		return "", time.Time{}, false
	}
	ticks := fields[19] // field 22 of the file: starttime
	n, err := strconv.ParseInt(ticks, 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	boot, err := os.ReadFile("/proc/stat")
	if err != nil {
		return "", time.Time{}, false
	}
	for _, line := range strings.Split(string(boot), "\n") {
		if rest, ok := strings.CutPrefix(line, "btime "); ok {
			secs, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
			if err != nil {
				return "", time.Time{}, false
			}
			return ticks, time.Unix(secs, 0).Add(time.Duration(n) * 10 * time.Millisecond), true // 100 ticks a second
		}
	}
	return "", time.Time{}, false
}

// ownerTag is this process's identity on a marker: <pid>:<start time>.
func ownerTag() string {
	ticks, _, _ := procStart(os.Getpid())
	return fmt.Sprintf("%d:%s", os.Getpid(), ticks)
}

// ownerAlive says an object belongs to a run that still lives. label is its marker's, "" for a set with none; created
// is when the object was made, the zero time when that is not known.
func ownerAlive(pid int, label string, created time.Time, start startOf) bool {
	ticks, at, ok := start(pid)
	if !ok {
		return false
	}
	if label != "" {
		return label == fmt.Sprintf("%d:%s", pid, ticks)
	}
	if created.IsZero() {
		return true
	}
	return !created.Before(at.Add(-slack))
}

// object is one podman object of a test set.
type object struct {
	kind, name string
	pid        int
	created    time.Time
	label      string // the owner label, on a marker
}

// listObjects is every object of the test sets that podman holds: those whose name matches pattern, a regular expression.
func listObjects(pattern string) []object {
	var found []object
	for _, kind := range []string{"ps", "pod", "volume", "network", "secret"} {
		args := map[string][]string{
			"ps":      {"ps", "-a"},
			"pod":     {"pod", "ls"},
			"volume":  {"volume", "ls"},
			"network": {"network", "ls"},
			"secret":  {"secret", "ls"},
		}[kind]
		format := "json"
		if kind == "secret" { // whose json is no JSON in podman 5.4
			format = `{"Name": "{{.Name}}"}`
		}
		out, err := exec.Command("podman", append(args, "--filter", "name="+pattern, "--format", format)...).Output()
		if err != nil {
			continue
		}
		if kind == "secret" {
			out = []byte("[" + strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", ",") + "]")
		}
		var rows []map[string]any
		if json.Unmarshal(out, &rows) != nil {
			continue
		}
		for _, row := range rows {
			name := nameOf(row)
			m := setName.FindStringSubmatch(name)
			if m == nil {
				continue
			}
			pid, _ := strconv.Atoi(m[1])
			o := object{kind: kind, name: name, pid: pid, created: createdOf(row)}
			if labels, ok := row["Labels"].(map[string]any); ok {
				o.label, _ = labels[ownerLabel].(string)
			}
			found = append(found, o)
		}
	}
	return found
}

// nameOf is the name in a row of podman's JSON: Names (a list), Name, name, or a secret's Spec.Name.
func nameOf(row map[string]any) string {
	if names, ok := row["Names"].([]any); ok && len(names) > 0 {
		s, _ := names[0].(string)
		return s
	}
	for _, key := range []string{"Name", "name"} {
		if s, ok := row[key].(string); ok {
			return s
		}
	}
	if spec, ok := row["Spec"].(map[string]any); ok {
		s, _ := spec["Name"].(string)
		return s
	}
	return ""
}

// createdOf is when a row says it was made: a number of seconds, or a time as a string. The zero time for none.
func createdOf(row map[string]any) time.Time {
	for _, key := range []string{"Created", "CreatedAt", "created"} {
		switch v := row[key].(type) {
		case float64:
			return time.Unix(int64(v), 0)
		case string:
			for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999 -0700 MST"} {
				if t, err := time.Parse(layout, v); err == nil {
					return t
				}
			}
		}
	}
	return time.Time{}
}

// remove takes an object out of podman, whatever holds it.
func remove(o object) {
	switch o.kind {
	case "ps":
		_ = exec.Command("podman", "rm", "-f", "-t", "0", o.name).Run()
	case "pod":
		_ = exec.Command("podman", "pod", "rm", "-f", o.name).Run()
	case "volume":
		_ = exec.Command("podman", "volume", "rm", "-f", o.name).Run()
	case "network":
		_ = exec.Command("podman", "network", "rm", "-f", o.name).Run()
	case "secret":
		_ = exec.Command("podman", "secret", "rm", o.name).Run()
	}
}

// removeAll removes objects in the order that frees what holds what: pods and containers, then networks, volumes and
// secrets.
func removeAll(objects []object) {
	for _, kind := range []string{"pod", "ps", "network", "volume", "secret"} {
		for _, o := range objects {
			if o.kind == kind {
				remove(o)
			}
		}
	}
}

// deadSets are the objects whose owner is dead. A marker's label speaks for every object of its pid.
func deadSets(objects []object, start startOf) []object {
	labels := map[int]string{}
	for _, o := range objects {
		if o.label != "" {
			labels[o.pid] = o.label
		}
	}
	var dead []object
	for _, o := range objects {
		if !ownerAlive(o.pid, labels[o.pid], o.created, start) {
			dead = append(dead, o)
		}
	}
	return dead
}

// systemdUnits are the slices and services of the test sets that systemd holds, by pid.
func systemdUnits() map[string]int {
	out, err := exec.Command("systemctl", "--user", "list-units", "--all", "--plain", "--no-legend", "--no-pager",
		"crate-test-*.slice", "crate-test-*.service").Output()
	if err != nil {
		return nil
	}
	units := map[string]int{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if m := setName.FindStringSubmatch(strings.TrimSuffix(strings.TrimSuffix(fields[0], ".slice"), ".service") + "-"); m != nil {
			pid, _ := strconv.Atoi(m[1])
			units[fields[0]] = pid
		}
	}
	return units
}

// sweepDead removes the sets of dead owners: the objects podman holds and the units systemd holds.
func sweepDead() {
	removeAll(deadSets(listObjects(`^crate-?test-`), procStart))
	for unit, pid := range systemdUnits() {
		if !ownerAlive(pid, "", time.Time{}, procStart) {
			_ = exec.Command("systemctl", "--user", "stop", unit).Run()
		}
	}
}

// markOwner puts this run's marker on the machine.
func markOwner() {
	_ = exec.Command("podman", "volume", "create", "--label", ownerLabel+"="+ownerTag(), fmt.Sprintf("cratetest-%d-owner", os.Getpid())).Run()
}

// cleanOwn removes every set of this run, whatever its tests did: the objects, the marker and the units.
func cleanOwn() {
	var own []object
	for _, o := range listObjects(fmt.Sprintf(`^crate-?test-(router-)?%d-`, os.Getpid())) {
		if o.pid == os.Getpid() {
			own = append(own, o)
		}
	}
	removeAll(own)
	_ = exec.Command("systemctl", "--user", "stop", fmt.Sprintf("crate-test-%d.slice", os.Getpid())).Run()
}

// cleanOnTheWayOut makes the paths that never return from m.Run clean up too: a TERM, INT or HUP, and the go test
// timeout, which panics a few seconds after its time and leaves the process no chance to. It gives a function that ends
// the watch, for the normal path.
func cleanOnTheWayOut() (stop func()) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-signals:
			cleanOwn()
			os.Exit(128 + int(sig.(syscall.Signal)))
		case <-done:
		}
	}()
	var timer *time.Timer
	if f := flag.Lookup("test.timeout"); f != nil {
		if d, err := time.ParseDuration(f.Value.String()); err == nil && d > 30*time.Second {
			timer = time.AfterFunc(d-20*time.Second, cleanOwn)
		}
	}
	return func() {
		close(done)
		signal.Stop(signals)
		if timer != nil {
			timer.Stop()
		}
	}
}

// parallelism is how many of the package's tests run at once: a number of the work's own, not the machine's CPU count.
// Each test is podman calls that wait on the store's locks and the engine, so more of them than this only wait longer
// (on a 64 core machine, a run of 64 starves itself), and a loaded 8 core machine does them best at this many. A person's
// own -parallel stays.
const parallelism = 8

// setParallel sets the package's parallelism, unless -parallel was given.
func setParallel() {
	given := false
	flag.Visit(func(f *flag.Flag) { given = given || f.Name == "test.parallel" })
	if !given {
		_ = flag.Set("test.parallel", strconv.Itoa(parallelism))
	}
}

// TestMain sweeps the sets of dead owners, marks this run, runs the tests, and removes this run's sets on every way out.
func TestMain(m *testing.M) {
	flag.Parse()
	setParallel()
	sweepDead()
	markOwner()
	stop := cleanOnTheWayOut()
	state, err := os.MkdirTemp("", "crate-system-state-") // the notes and locks of the changes these tests make
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_STATE_HOME", state)
	os.Setenv("CRATE_SLICE", fmt.Sprintf("crate-test-%d", os.Getpid()))
	code := m.Run()
	stop()
	cleanOwn()
	os.RemoveAll(state)
	os.Exit(code)
}

// --- the tests of the harness ---

func fakeStart(procs map[int]string, at time.Time) startOf {
	return func(pid int) (string, time.Time, bool) {
		ticks, ok := procs[pid]
		return ticks, at, ok
	}
}

// An owner is alive only while its pid is, and, with a marker, only while the process's start time is the marker's: a
// reused pid is never taken for the run that made the set.
func TestAnOwnerIsAliveOnlyWhileItsProcessIsTheOneThatMadeTheSet(t *testing.T) {
	started := time.Now().Add(-time.Hour)
	live := fakeStart(map[int]string{100: "5000"}, started)
	before, after := started.Add(-time.Hour), started.Add(time.Minute)
	rows := []struct {
		name    string
		pid     int
		label   string
		created time.Time
		want    bool
	}{
		{"a marker of the process that lives", 100, "100:5000", time.Time{}, true},
		{"a marker of an earlier process of a reused pid", 100, "100:4000", time.Time{}, false},
		{"a pid with no process", 200, "200:5000", time.Time{}, false},
		{"no marker, made after the process started", 100, "", after, true},
		{"no marker, made before the process that holds the pid started (a reused pid)", 100, "", before, false},
		{"no marker, made within the slack of the start", 100, "", started.Add(-slack / 2), true},
		{"no marker, and no age to tell by", 100, "", time.Time{}, true},
		{"no marker, a pid with no process", 200, "", after, false},
	}
	for _, row := range rows {
		if got := ownerAlive(row.pid, row.label, row.created, live); got != row.want {
			t.Errorf("%s: expected alive %v, got %v", row.name, row.want, got)
		}
	}
}

// This process reads its own start the same way as the sweep does, so its own sets are its own.
func TestThisRunsOwnerTagIsItsPidAndStart(t *testing.T) {
	ticks, at, ok := procStart(os.Getpid())
	if !ok || ticks == "" || at.After(time.Now()) || at.Before(time.Now().Add(-24*time.Hour)) {
		t.Fatalf("expected this process's start, got %q %v %v", ticks, at, ok)
	}
	if !ownerAlive(os.Getpid(), ownerTag(), time.Time{}, procStart) {
		t.Error("expected this run to be its own sets' live owner")
	}
	if ownerAlive(os.Getpid(), fmt.Sprintf("%d:%s", os.Getpid(), "1"), time.Time{}, procStart) {
		t.Error("expected a marker with another start time for this pid not to be this run's")
	}
}

// The sweep, on real podman: the sets of a dead owner (with a marker, and without one) go; this run's, and those of a
// live process that is not this one, stay; and a marker of a reused pid does not keep what the pid's old process made.
func TestTheSweepRemovesTheSetsOfDeadOwnersAndNoOthers(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatalf("these tests run on real podman: %v", err)
	}
	dead := deadPid(t)
	other := exec.Command("sleep", "300") // a live process that is not this one
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	unmarked := exec.Command("sleep", "300") // a live process whose sets have no marker
	if err := unmarked.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unmarked.Process.Kill(); _ = unmarked.Wait() })
	var made []string
	net := func(name string, labels ...string) {
		args := []string{"network", "create"}
		for _, l := range labels {
			args = append(args, "--label", l)
		}
		if out, err := exec.Command("podman", append(args, name)...).CombinedOutput(); err != nil {
			t.Fatalf("podman network create %s: %v\n%s", name, err, out)
		}
		made = append(made, name)
	}
	vol := func(name string, labels ...string) {
		args := []string{"volume", "create"}
		for _, l := range labels {
			args = append(args, "--label", l)
		}
		if out, err := exec.Command("podman", append(args, name)...).CombinedOutput(); err != nil {
			t.Fatalf("podman volume create %s: %v\n%s", name, err, out)
		}
		made = append(made, name)
	}
	t.Cleanup(func() {
		for _, n := range made {
			_ = exec.Command("podman", "network", "rm", "-f", n).Run()
			_ = exec.Command("podman", "volume", "rm", "-f", n).Run()
		}
	})
	tagOf := func(pid int) string {
		ticks, _, _ := procStart(pid)
		return fmt.Sprintf("%d:%s", pid, ticks)
	}
	gone := []string{
		fmt.Sprintf("cratetest-%d-1", dead),       // no marker, owner dead (the sets made before the label)
		fmt.Sprintf("cratetest-%d-2-tools", dead), // the same set
		fmt.Sprintf("cratetest-router-%d-3", dead),
	}
	for _, n := range gone {
		net(n)
	}
	vol(fmt.Sprintf("cratetest-%d-owner", dead), ownerLabel+"="+fmt.Sprintf("%d:12345", dead)) // a marker, owner dead
	gone = append(gone, fmt.Sprintf("cratetest-%d-owner", dead))
	stays := []string{
		fmt.Sprintf("cratetest-%d-77-sweeptest", os.Getpid()), // this run's
		fmt.Sprintf("cratetest-%d-5", unmarked.Process.Pid),   // a live process's, with no marker, made after it started
	}
	for _, n := range stays {
		net(n)
	}
	vol(fmt.Sprintf("cratetest-%d-owner", other.Process.Pid), ownerLabel+"="+tagOf(other.Process.Pid))
	stays = append(stays, fmt.Sprintf("cratetest-%d-owner", other.Process.Pid))
	// a live pid whose marker is another process's: the pid was reused, so its set is dead
	reused := fmt.Sprintf("cratetest-%d-owner", os.Getppid())
	if os.Getppid() > 1 {
		vol(reused, ownerLabel+"="+fmt.Sprintf("%d:1", os.Getppid()))
		gone = append(gone, reused)
	}

	sweepDead()

	held := map[string]bool{}
	for _, o := range listObjects(`^crate-?test-`) {
		held[o.name] = true
	}
	for _, n := range gone {
		if held[n] {
			t.Errorf("expected the dead owner's %s removed", n)
		}
	}
	for _, n := range stays {
		if !held[n] {
			t.Errorf("expected the live owner's %s kept", n)
		}
	}
}

// deadPid is a pid that no process holds now: that of a process that has run and been waited for.
func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}
