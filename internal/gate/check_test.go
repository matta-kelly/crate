package gate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/matta-kelly/crate/internal/record"
)

// A check reports its own sub-steps as crate-step: lines on its output: each becomes a line of the run's record,
// with its name, seconds, result and note, and any other line is left alone.
func TestAChecksCrateStepLinesAreRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crate", "log.jsonl")
	var out bytes.Buffer
	rec := record.Start(path, nil, record.Line{Kind: "check", Repo: "que-pasa", System: "crate-que-pasa-check"})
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
		{Step: "build", Seconds: 12.5, Result: record.Pass, Note: "compiled in 12s"},
		{Step: "test", Seconds: 3.2, Result: record.Fail, Note: "one test failed"},
		{Step: "setup", Seconds: 0, Result: record.Error},
	}
	for i, l := range lines {
		if l.Step != wantSteps[i].Step || l.Seconds != wantSteps[i].Seconds || l.Result != wantSteps[i].Result || l.Note != wantSteps[i].Note {
			t.Errorf("line %d = %+v, want %+v", i, l, wantSteps[i])
		}
		if l.Run == "" || l.Kind != "check" || l.Repo != "que-pasa" || l.System != "crate-que-pasa-check" || l.At == "" {
			t.Errorf("line %d lost the run's fields: %+v", i, l)
		}
	}
}

// A crate-step: line a check prints with no newline before its output ends is still recorded.
func TestAChecksLastCrateStepLineWithoutANewlineIsRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crate", "log.jsonl")
	var out bytes.Buffer
	w := &stepWriter{out: &out, rec: record.Start(path, nil, record.Line{Kind: "check"})}
	if _, err := w.Write([]byte("crate-step: lint 1 fail")); err != nil {
		t.Fatal(err)
	}
	w.flush()
	lines := recordedSteps(t, path)
	if len(lines) != 1 || lines[0].Step != "lint" || lines[0].Result != record.Fail {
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
