package gate

import (
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/record"
)

// reasonOfOutput is what a check that printed text says of its failure, as the run's record takes it.
func reasonOfOutput(text string) string {
	said := &lastLines{}
	_, _ = said.Write([]byte(text))
	said.flush()
	return said.whole()
}

// A reason says what broke: the first failure and its message, "and N more" for the rest, never the tail of the output,
// which is "ok ... ok ... FAIL". Each shape of failure a check prints, as it prints it.
func TestAReasonPicksTheFailureNotTheTail(t *testing.T) {
	rows := []struct {
		name, output, want string
	}{
		{"a go test failure, and the packages that passed after it",
			"--- FAIL: TestSeal (0.01s)\n    seal_test.go:42: expected 3, got 4\nFAIL\nFAIL\tgithub.com/o/r/seal\t0.011s\nok  \tgithub.com/o/r/units\t0.002s\n? \tgithub.com/o/r/node\t[no test files]\nok  \tgithub.com/o/r/live\t0.026s\nFAIL\n",
			"--- FAIL: TestSeal (0.01s) | seal_test.go:42: expected 3, got 4"},
		{"a nested subtest, its message under it",
			"--- FAIL: TestSeal (0.01s)\n    --- FAIL: TestSeal/a_key (0.00s)\n        seal_test.go:42: a key of 3 bytes is refused\nFAIL\nFAIL\tgithub.com/o/r/seal\t0.011s\nok  \tgithub.com/o/r/units\t0.002s\n",
			"--- FAIL: TestSeal (0.01s) | --- FAIL: TestSeal/a_key (0.00s) | seal_test.go:42: a key of 3 bytes is refused"},
		{"a verbose go test, whose message comes before its --- FAIL",
			"=== RUN   TestSeal\n    seal_test.go:42: expected 3, got 4\n--- FAIL: TestSeal (0.01s)\nFAIL\n",
			"seal_test.go:42: expected 3, got 4 | --- FAIL: TestSeal (0.01s)"},
		{"two go test failures",
			"--- FAIL: TestA (0.00s)\n    a_test.go:1: first\n--- FAIL: TestB (0.00s)\n    b_test.go:2: second\n--- FAIL: TestC (0.00s)\nFAIL\n",
			"--- FAIL: TestA (0.00s) | a_test.go:1: first (and 2 more)"},
		{"a panic, with its stack",
			"ok  \tgithub.com/o/r/a\t0.1s\npanic: runtime error: index out of range [3] with length 3\n\ngoroutine 7 [running]:\nmain.run()\n\t/src/main.go:40 +0x1d\nFAIL\tgithub.com/o/r/b\t0.2s\n",
			"panic: runtime error: index out of range [3] with length 3"},
		{"a compile error",
			"# github.com/o/r/seal\n./seal.go:12:3: undefined: sealKey\n./seal.go:20:9: cannot use x (variable of type int) as string value\nFAIL\tgithub.com/o/r/seal [build failed]\n",
			"./seal.go:12:3: undefined: sealKey (and 1 more)"},
		{"a TAP failure, its diagnostic under it",
			"ok 1 - a land\nnot ok 2 - a red change is not landed\n# code=0\n# the output said nothing\nok 3 - main did not move\n1..3\n",
			"not ok 2 - a red change is not landed | # code=0 | # the output said nothing"},
		{"a bats failure",
			"1..2\nok 1 lands\nnot ok 2 refuses a red change\n# (in test file t.bats, line 9)\n#   `[ \"$status\" -eq 1 ]' failed\n",
			"not ok 2 refuses a red change | # (in test file t.bats, line 9) | # `[ \"$status\" -eq 1 ]' failed"},
		{"an error line, beneath just's own recipe line, which is no cause",
			"validate: seal\nError: the key did not seal\nerror: Recipe `validate` failed on line 9 with exit code 1\n",
			"Error: the key did not seal"},
		{"a script that only exits 1: the end of what it said",
			"validating seal\nthe key did not seal\n",
			"validating seal | the key did not seal"},
		{"only just's recipe line: the end, since no failure is marked",
			"building\nerror: Recipe `check` failed on line 9 with exit code 1\n",
			"building | error: Recipe `check` failed on line 9 with exit code 1"},
	}
	for _, row := range rows {
		if got := reasonOfOutput(row.output); got != row.want {
			t.Errorf("%s:\n  want %q\n  got  %q", row.name, row.want, got)
		}
	}
}

// A reason stays within the contract's 500 characters, with its count, and a test step's reason is its own failure.
func TestAReasonKeepsTheLimitAndTheCount(t *testing.T) {
	long := "--- FAIL: TestLong (0.00s)\n    a_test.go:1: " + strings.Repeat("x", 900) + "\n--- FAIL: TestOther (0.00s)\n"
	got := reasonOfOutput(long)
	if n := len([]rune(got)); n > record.ReasonMax || !strings.HasSuffix(got, " (and 1 more)") {
		t.Errorf("expected at most %d characters ending in the count, got %d: %q", record.ReasonMax, n, got)
	}

	said := &lastLines{}
	_, _ = said.Write([]byte("--- FAIL: TestEarly (0.00s)\n    e_test.go:1: early\n"))
	if got := said.stepped(); got != "--- FAIL: TestEarly (0.00s) | e_test.go:1: early" { // the first step ends at its crate-step: line
		t.Errorf("the first step's reason is its own, got %q", got)
	}
	_, _ = said.Write([]byte("not ok 1 - own failure\n# its own diagnostic\n"))
	said.flush()
	if got := said.stepped(); got != "not ok 1 - own failure | # its own diagnostic" {
		t.Errorf("a step's reason is its own failure, not an earlier step's, got %q", got)
	}
}
