package gate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/record"
)

// A check reports its own sub-steps as crate-step: lines on its output: each becomes a line of the run's record,
// with its name, seconds, verdict and, for a failure, its reason, and any other line is left alone.
func TestAChecksCrateStepLinesAreRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crate", "log.jsonl")
	var out bytes.Buffer
	rec := record.Start(path, nil, record.Line{Layer: record.LayerCheck, Repo: "que-pasa", System: "crate-que-pasa-check"})
	w := &stepWriter{out: &out, rec: rec}

	// the lines arrive split across writes, as a command's output does
	if _, err := w.Write([]byte("building the app\ncrate-step: build 12.5 pass compiled in 12s\ncrate-step: test ")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("3.2 fail one test failed\ncrate-step: setup 0 error\nnot a step\ncrate-step: build x pass\n")); err != nil {
		t.Fatal(err)
	}
	w.flush()

	want := "building the app\n" +
		"crate-step: build 12.5 pass compiled in 12s\n" +
		"crate-step: test 3.2 fail one test failed\n" +
		"crate-step: setup 0 error\n" +
		"not a step\n" +
		"crate-step: build x pass\n"
	if got := out.String(); got != want {
		t.Errorf("the check's output = %q, want %q", got, want)
	}

	lines := recordedSteps(t, path)
	if len(lines) != 3 {
		t.Fatalf("recorded %d lines, want 3: %+v", len(lines), lines)
	}
	wantSteps := []record.Line{
		{Step: "build", DurationS: 12.5, Verdict: record.Pass},
		{Step: "test", DurationS: 3.2, Verdict: record.Fail, Reason: "one test failed"},
		{Step: "setup", DurationS: 0, Verdict: record.Error, Reason: "the step printed nothing"},
	}
	for i, l := range lines {
		if l.Step != wantSteps[i].Step || l.DurationS != wantSteps[i].DurationS || l.Verdict != wantSteps[i].Verdict || l.Reason != wantSteps[i].Reason {
			t.Errorf("line %d = %+v, want %+v", i, l, wantSteps[i])
		}
		if l.Run == "" || l.Layer != "check" || l.Repo != "que-pasa" || l.System != "crate-que-pasa-check" || l.Ts == "" {
			t.Errorf("line %d lost the run's fields: %+v", i, l)
		}
	}
}

// A crate-step: line a check prints with no newline before its output ends is still recorded.
func TestAChecksLastCrateStepLineWithoutANewlineIsRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crate", "log.jsonl")
	var out bytes.Buffer
	w := &stepWriter{out: &out, rec: record.Start(path, nil, record.Line{Layer: record.LayerCheck})}
	if _, err := w.Write([]byte("crate-step: lint 1 fail")); err != nil {
		t.Fatal(err)
	}
	w.flush()
	lines := recordedSteps(t, path)
	if len(lines) != 1 || lines[0].Step != "lint" || lines[0].Verdict != record.Fail {
		t.Fatalf("lines = %+v", lines)
	}
}

// recordedSteps reads the record lines at path.
func recordedSteps(t *testing.T, path string) []record.Line {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []record.Line
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var l record.Line
		if err := json.Unmarshal(scan.Bytes(), &l); err != nil {
			t.Fatalf("not a JSON line: %q: %v", scan.Text(), err)
		}
		lines = append(lines, l)
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

// A check that prints what broke, then a crate-step: line that says the step failed: the step's reason is its own
// output, never a stack trace, and the run's total names the test step, not the crate step that ran it.
func TestAFailedTestStepsReasonIsItsOwnOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	rec := record.Start(path, nil, record.Line{Layer: record.LayerCheck, Repo: "dazoo"})
	said := &lastLines{}
	w := &stepWriter{out: io.Discard, rec: rec, tail: said}
	script := "validate: seal\n" +
		"crate-step: test:tests/a.sh 1.0 pass\n" +
		"seal: the key did not seal\n" +
		"  at seal (/app/seal.js:12:3)\n" +
		"    at main (/app/main.js:4:1)\n" +
		"expected 3, got 4\n" +
		"crate-step: test:tests/e2e/seal.sh 2.5 fail\n" +
		"error: Recipe `validate` failed on line 9 with exit code 1\n"
	_, _ = w.Write([]byte(script))
	w.flush()
	said.flush()
	rec.Step("test").EndWith(errors.New("exit 1"), said.whole())
	rec.End(record.Fail, record.Detail{})

	lines := recordedSteps(t, path)
	total := lines[len(lines)-1]
	if total.FailedCheck != "test:tests/e2e/seal.sh" || total.Reason != "seal: the key did not seal | expected 3, got 4" {
		t.Errorf("total = %q: %q", total.FailedCheck, total.Reason)
	}
	if got := lines[2].Reason; got != "validate: seal | seal: the key did not seal | expected 3, got 4" {
		t.Errorf("the check step's reason = %q, want the end of what it printed, without just's own line", got)
	}
}

// A reason is the last meaningful lines, in order, at most 500 characters, and a stack trace is not one.
func TestAReasonIsTheLastMeaningfulLines(t *testing.T) {
	trace := []string{"goroutine 7 [running]:", "main.run()", "\t/src/main.go:40 +0x1d", "Traceback (most recent call last):", `  File "x.py", line 3`}
	got := reasonOf(append([]string{"boom: it broke", "", "FAIL"}, trace...))
	if got != "boom: it broke | FAIL | main.run()" {
		t.Errorf("reason = %q", got)
	}
	long := strings.Repeat("x", 800)
	if got := reasonOf([]string{"first", long}); len([]rune(got)) > record.ReasonMax {
		t.Errorf("a reason of %d characters", len([]rune(got)))
	}
	if got := reasonOf([]string{"", "  "}); got != "" {
		t.Errorf("reason of nothing = %q", got)
	}
}

// A tree is refused before anything of it is made when its justfile lacks one of the four, with the names of those, or when it
// has a scripts/check.sh. A recipe may be quiet, take parameters or need others; a variable, a comment or a longer name is none.
func TestATreeThatTheFourCommandsDoNotCheckAloneIsRefused(t *testing.T) {
	const rest = "format:\nlint:\ntypes:\n"
	for name, row := range map[string]struct{ justfile, script, says string }{
		"the four":                    {rest + "test:\n    true\n", "", ""},
		"a quiet one":                 {rest + "@test:\n", "", ""},
		"one that needs others":       {rest + "test: build (unit \"a\")\n", "", ""},
		"one with parameters":         {rest + "test *args='a':\n", "", ""},
		"the last line, not ended":    {rest + "test:", "", ""},
		"no justfile":                 {"", "", "no recipe for format, lint, types, test"},
		"two short":                   {"format:\ntest:\n", "", "no recipe for lint, types"},
		"a variable of the name":      {rest + "test := 'x'\n", "", "no recipe for test"},
		"a comment":                   {rest + "# test:\n", "", "no recipe for test"},
		"a longer name":               {rest + "test-unit:\n", "", "no recipe for test"},
		"a line of another recipe":    {rest + "all:\n    test: x\n", "", "no recipe for test"},
		"a check.sh beside the four":  {rest + "test:\n", "true\n", "scripts/check.sh is there"},
		"a check.sh, and no justfile": {"", "true\n", "scripts/check.sh is there"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for path, text := range map[string]string{"justfile": row.justfile, "scripts/check.sh": row.script} {
				if text == "" {
					continue
				}
				if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755), os.WriteFile(filepath.Join(dir, path), []byte(text), 0o644)); err != nil {
					t.Fatal(err)
				}
			}
			err := checkCommands(dir)
			if row.says == "" && err != nil || row.says != "" && (!fault.IsChange(err) || !strings.Contains(err.Error(), row.says)) {
				t.Errorf("expected %q, as the change's fault, got %v", row.says, err)
			}
		})
	}
}
