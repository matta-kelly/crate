package record

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/secrets"
)

// sha is a full commit sha, as every line of the record holds one.
const sha = "5859002abcde0123456789abcdef0123456789ab"

func read(t *testing.T, path string) []Line {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []Line
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var l Line
		if err := json.Unmarshal(scan.Bytes(), &l); err != nil {
			t.Fatalf("not a JSON line: %q: %v", scan.Text(), err)
		}
		lines = append(lines, l)
	}
	return lines
}

func TestStepsAndTotalInOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crate", "log.jsonl")
	var out bytes.Buffer
	r := Start(path, &out, Line{Layer: LayerCheck, Repo: "que-pasa", System: "crate-que-pasa-check"})
	r.SetCommit(sha)
	r.Step(Hold).End(nil)
	r.Step(Image).End(nil)
	r.Step(Build).For("shop").End(nil)
	r.Step(Setup).End(fault.Change(errors.New("npm ci: exit 1\nmore")))
	r.End(Fail, Detail{})
	r.End(Pass, Detail{}) // a second End does nothing

	lines := read(t, path)
	var steps []string
	for _, l := range lines {
		steps = append(steps, l.Step+":"+l.Verdict)
		if l.Run != lines[0].Run || l.Layer != "check" || l.Event != "landed" || l.Source != "crate" || l.SchemaVersion != 1 ||
			l.Repo != "que-pasa" || l.Commit != sha || l.Ts == "" {
			t.Errorf("a line lost the run's fields: %+v", l)
		}
	}
	if got := strings.Join(steps, " "); got != "hold:pass image:pass build:pass setup:fail total:fail" {
		t.Fatalf("steps = %q", got)
	}
	if lines[2].App != "shop" {
		t.Errorf("a build's app = %q", lines[2].App)
	}
	if lines[3].Reason != "npm ci: exit 1 | more" {
		t.Errorf("a failed step's reason = %q", lines[3].Reason)
	}
	// the total says what failed from the failing step, with no word from its caller
	if total := lines[4]; total.FailedCheck != "setup" || total.Reason != "npm ci: exit 1 | more" || total.LogRef != "" {
		t.Errorf("the total of a run with no output file = %+v", total)
	}
	if got := strings.TrimSpace(out.String()); got != "crate: hold 0s, image 0s, build 0s (shop), setup 0s (fail); total 0s, fail" {
		t.Errorf("summary = %q", got)
	}
}

func TestEachRunHasItsOwnID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	Start(path, nil, Line{Layer: LayerMirror}).End(Pass, Detail{})
	Start(path, nil, Line{Layer: LayerMirror}).End(Pass, Detail{})
	lines := read(t, path)
	if len(lines) != 2 || lines[0].Run == lines[1].Run {
		t.Fatalf("lines = %+v", lines)
	}
}

func TestNilRunRecordsNothing(t *testing.T) {
	var r *Run
	r.SetCommit("x")
	r.Step(Hold).End(errors.New("no"))
	r.End(Pass, Detail{})
	r.Output(t.TempDir()).Write([]byte("x"))
}

func TestUnwritablePathIsDropped(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	r := Start(filepath.Join(blocker, "log.jsonl"), &out, Line{Layer: LayerWork})
	r.Step(Tools).End(nil)
	r.End(Pass, Detail{})
	if !strings.Contains(out.String(), "tools 0s; total 0s, pass") {
		t.Errorf("the summary should print with no file: %q", out.String())
	}
}

func TestSummaryWithNoSteps(t *testing.T) {
	if got := Summary([]Line{{Step: Total, DurationS: 2.6, Verdict: Fail}}); got != "crate: total 3s, fail" {
		t.Errorf("summary = %q", got)
	}
}

func TestPerson(t *testing.T) {
	for _, row := range []struct{ state, home, want string }{
		{"/s", "/h", "/s/crate/log.jsonl"},
		{"", "/h", "/h/.local/state/crate/log.jsonl"},
		{"", "", ""}, // no place for a record: a line is dropped, never written in the caller's folder
	} {
		t.Setenv("XDG_STATE_HOME", row.state)
		t.Setenv("HOME", row.home)
		if got := Person(); got != row.want {
			t.Errorf("XDG_STATE_HOME=%q HOME=%q: expected %q, got %q", row.state, row.home, row.want, got)
		}
	}
}

func TestAServerRecordGoesToTheJournal(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "journal.sock")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	was, wasSock := Journal, journalSocket
	Journal, journalSocket = true, sock
	defer func() { Journal, journalSocket = was, wasSock }()

	run := Start(filepath.Join(t.TempDir(), "log.jsonl"), nil, Line{Layer: LayerLand, Repo: "dazoo", Commit: sha})
	run.End(Pass, Detail{})

	buf := make([]byte, 4096)
	l.SetDeadline(time.Now().Add(2 * time.Second))
	n, err := l.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	got := string(buf[:n])
	if !strings.HasPrefix(got, "SYSLOG_IDENTIFIER=crate\nPRIORITY=6\nMESSAGE={") || !strings.Contains(got, `"layer":"land"`) || !strings.HasSuffix(got, "}\n") {
		t.Fatalf("journal entry %q", got)
	}
}

func TestAPersonsRecordStaysOutOfTheJournal(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "journal.sock")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	was, wasSock := Journal, journalSocket
	Journal, journalSocket = false, sock
	defer func() { Journal, journalSocket = was, wasSock }()

	Start(filepath.Join(t.TempDir(), "log.jsonl"), nil, Line{Layer: LayerWork}).End(Pass, Detail{})

	l.SetDeadline(time.Now().Add(200 * time.Millisecond))
	if n, err := l.Read(make([]byte, 64)); err == nil {
		t.Fatalf("a person's run sent %d bytes to the journal", n)
	}
}

// A step that fails is a fail when the failure is the change's own, and an error for any other: crate's own machinery
// (a podman call that timed out, a registry that did not answer) is never a verdict on the change.
func TestAStepsVerdictSaysWhoseFaultItIs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crate", "log.jsonl")
	var out bytes.Buffer
	r := Start(path, &out, Line{Layer: LayerCheck, Repo: "que-pasa"})
	r.SetCommit(sha)
	r.Step(Image).End(errors.New("podman image exists did not finish within 30s"))
	r.Step(Setup).End(fault.Change(errors.New("npm ci: exit 1")))
	r.Step("test").EndWith(fmt.Errorf("wrapped: %w", fault.Change(errors.New("just test exited 1"))), "the tests are red")
	r.End(VerdictOf(errors.New("podman did not answer")), Detail{})

	var got []string
	for _, l := range read(t, path) {
		got = append(got, l.Step+":"+l.Verdict)
	}
	if want := "image:error setup:fail test:fail total:error"; strings.Join(got, " ") != want {
		t.Errorf("expected %q, got %q", want, strings.Join(got, " "))
	}
	if want := "crate: image 0s (error), setup 0s (fail), test 0s (fail); total 0s, error"; !strings.Contains(out.String(), want) {
		t.Errorf("expected the summary %q, got %q", want, out.String())
	}
	lines := read(t, path)
	if total := lines[len(lines)-1]; total.FailedCheck != "image" || !strings.Contains(total.Reason, "podman image exists") {
		t.Errorf("expected the total to name the step image and the machinery, got %+v", total)
	}
}

func TestVerdictOfIsFailOnlyForTheChangesOwn(t *testing.T) {
	if got := VerdictOf(fault.Change(errors.New("red"))); got != Fail {
		t.Errorf("a marked failure: expected fail, got %s", got)
	}
	for _, err := range []error{errors.New("registry: i/o timeout"), context.DeadlineExceeded, fmt.Errorf("wrap: %w", errors.New("x"))} {
		if got := VerdictOf(err); got != Error {
			t.Errorf("%v: expected error, got %s", err, got)
		}
	}
}

// A value crate holds as a secret never reaches the record: not a run's output file (what the run writes, its failure's
// reason and its summary), and not a line of the record (a reason from a tool that echoed its input).
func TestNoSecretReachesARunsOutputOrItsLines(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	secret := "registry-write-token-0123456789"
	if err := os.MkdirAll(filepath.Join(config, "crate"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "crate", "push-auth.json"), []byte(`{"auths":{"ghcr.io":{"password":"`+secret+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "log.jsonl")
	r := Start(path, nil, Line{Layer: LayerCheck, Repo: "r", Commit: sha})
	out := r.Output(filepath.Join(dir, "output"))
	half := len(secret) / 2
	_, _ = out.Write([]byte("the push said " + secret[:half]))
	_, _ = out.Write([]byte(secret[half:] + "\n"))
	r.Step(Push).End(errors.New("push: denied for " + secret))
	r.End(Error, Detail{Reason: "podman: " + secret})

	files, _ := filepath.Glob(filepath.Join(dir, "output", "*.log"))
	if len(files) != 1 {
		t.Fatalf("expected one output file, got %v", files)
	}
	for _, file := range append(files, path) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), secret) || strings.Contains(string(data), secret[:half]+secret[half:]) {
			t.Errorf("%s: expected no secret, got\n%s", file, data)
		}
		if !strings.Contains(string(data), "***") {
			t.Errorf("%s: expected the secret masked as ***, got\n%s", file, data)
		}
	}
}

// A value held as a secret that is also a word (a development password that is the repo's name) is masked in what a tool said,
// and in nothing that crate says itself, so the line keeps to the contract.
func TestAMaskedValueLeavesWhatCrateWrites(t *testing.T) {
	t.Cleanup(secrets.Hold("stateball", "services"))
	path := filepath.Join(t.TempDir(), "log.jsonl")
	r := Start(path, nil, Line{Layer: LayerWork, Repo: "stateball", System: "stateball-main", Commit: sha})
	r.Step(Services).End(errors.New("password " + strings.Repeat("x", ReasonMax-16) + " stateball"))
	r.Append("test:stateball", 0, Fail, "no login as stateball")
	r.End(Fail, Detail{App: "stateball", Branch: "stateball", LogRef: "n:/stateball/work.log"})

	lines := read(t, path)
	step, test, total := lines[0], lines[1], lines[2]
	for _, l := range lines {
		if l.Repo != "stateball" || l.System != "stateball-main" {
			t.Errorf("expected the repo and the system as they are, got %+v", l)
		}
	}
	if step.Step != Services || total.App != "stateball" || total.Branch != "stateball" || total.LogRef != "n:/stateball/work.log" {
		t.Errorf("expected what crate writes as it is, got %+v and %+v", step, total)
	}
	if strings.Contains(step.Reason, "stateb") || !strings.HasSuffix(step.Reason, "***") {
		t.Errorf("expected the secret masked before the reason is cut, got %q", step.Reason)
	}
	if test.Step != "test:***" || test.Reason != "no login as ***" || total.FailedCheck != "test:***" || total.Reason != "no login as ***" {
		t.Errorf("expected what the check said masked, got %+v and %+v", test, total)
	}
}
