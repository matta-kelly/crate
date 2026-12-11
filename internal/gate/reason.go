package gate

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/matta-kelly/crate/internal/record"
)

// A reason is the short line a failed run's total says: what broke, from the failing output. lastLines keeps the last
// lines a check printed, and reason makes of them the last meaningful ones: the error, never a stack trace.

// keepLines is how many of the last lines of a check's output lastLines keeps.
const keepLines = 60

// reasonLines is the most lines a reason holds, and reasonBudget the most characters (the contract's maxLength, less
// a little room for the joints).
const (
	reasonLines  = 5
	reasonBudget = record.ReasonMax - 10
)

// lastLines is the last lines of a check's output, whole and since its last crate-step: line, so a test's reason is its own
// output and the check's is the end of all of it. It is a writer: a check's stdout and stderr both go to it.
type lastLines struct {
	mu      sync.Mutex
	partial string
	all     []string // the last keepLines lines
	segment []string // the lines since the last crate-step: line
	// the first failure each says, and how many there are: the whole output's, and the lines since the last crate-step: line
	failAll, failSegment failures
}

func (t *lastLines) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.partial += string(p)
	for {
		i := strings.IndexByte(t.partial, '\n')
		if i < 0 {
			break
		}
		t.add(strings.TrimSuffix(t.partial[:i], "\r"))
		t.partial = t.partial[i+1:]
	}
	return len(p), nil
}

// addLine takes in one whole line.
func (t *lastLines) addLine(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.add(line)
}

func (t *lastLines) add(line string) {
	t.failAll.line(line)
	t.failSegment.line(line)
	t.all = append(t.all, line)
	if len(t.all) > keepLines {
		t.all = t.all[len(t.all)-keepLines:]
	}
	t.segment = append(t.segment, line)
	if len(t.segment) > keepLines {
		t.segment = t.segment[len(t.segment)-keepLines:]
	}
}

// flush takes in a last line with no newline.
func (t *lastLines) flush() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.partial != "" {
		t.add(t.partial)
		t.partial = ""
	}
}

// stepped ends the segment: a crate-step: line came, and the lines before it were that step's.
func (t *lastLines) stepped() (reason string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	reason = t.failSegment.reason(t.segment)
	t.segment, t.failSegment = nil, failures{}
	return reason
}

// whole is the reason from the end of all the output.
func (t *lastLines) whole() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.failAll.reason(t.all)
}

var (
	// a line of a stack trace or of a step's own bookkeeping: not what broke
	noise = regexp.MustCompile(`^\s+at\s|^\s*File "|^goroutine \d+|^Traceback|^\s*[\^~]+$|^\s+\S+\.go:\d+ \+0x|^crate-step:|^\s*$`)
)

// reasonOf is the last meaningful lines of lines, in order, joined on one line, at most record.ReasonMax characters:
// the end of them, since a failure says what broke last.
func reasonOf(lines []string) string {
	var picked []string
	size := 0
	for i := len(lines) - 1; i >= 0 && len(picked) < reasonLines; i-- {
		line := strings.TrimSpace(lines[i])
		if noise.MatchString(lines[i]) || line == "" {
			continue
		}
		if size+utf8.RuneCountInString(line)+3 > reasonBudget && len(picked) > 0 {
			break
		}
		if n := utf8.RuneCountInString(line); n > reasonBudget {
			line = string([]rune(line)[n-reasonBudget:])
		}
		size += utf8.RuneCountInString(line) + 3
		picked = append(picked, line)
	}
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return strings.Join(picked, " | ")
}

// why is what a run says of its failure: its failing step's reason, else err's first line.
func why(rec *record.Run, err error) string {
	if _, reason := rec.Failure(); reason != "" {
		return reason
	}
	if err != nil {
		return firstLine(err)
	}
	return ""
}

// first is the first of values that is not "".
func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// failures finds the failures in a stream of lines: the first one whole, and how many there are. A reader should have
// what broke from the reason, not the tail of the output: the first line that marks a failure (a Go test's
// "--- FAIL: <Test>", a panic, a TAP or bats "not ok", an error, a compiler's file:line error, a package's FAIL) with the
// lines that say it (a test's indented messages, a TAP diagnostic), then "and N more" for the rest.
type failures struct {
	first   []string // the first failure: its marker, then its message lines
	count   int
	open    bool     // the last failure still takes message lines
	pending []string // the indented lines just before a line (a verbose test says its message before its --- FAIL)
}

// messageMax is the most message lines a failure keeps.
const messageMax = 4

var (
	goFail     = regexp.MustCompile(`^\s*--- FAIL: \S`)
	goPackage  = regexp.MustCompile(`^FAIL(\s|$)`)
	panicLine  = regexp.MustCompile(`^panic: `)
	tapFail    = regexp.MustCompile(`^not ok\b`)
	errorLine  = regexp.MustCompile(`^(error|Error|ERROR)(:|\s)`)
	wrapper    = regexp.MustCompile("^error: Recipe `")                         // just's own line about a failed recipe
	compileErr = regexp.MustCompile(`^[^\s:]+\.[A-Za-z]{1,4}:\d+(:\d+)?:\s*\S`) // file.go:12:3: undefined: x
	testMsg    = regexp.MustCompile(`^\s+\S+\.[A-Za-z]{1,4}:\d+:`)              //     a_test.go:12: expected 3
)

// line takes in one line of the output.
func (f *failures) line(line string) {
	if f.open && f.takes(line) {
		return
	}
	f.open = false
	marker := goFail.MatchString(line) || panicLine.MatchString(line) || tapFail.MatchString(line) ||
		(errorLine.MatchString(line) && !wrapper.MatchString(line)) || compileErr.MatchString(line) ||
		(goPackage.MatchString(line) && f.count == 0)
	if !marker {
		if testMsg.MatchString(line) {
			f.pending = append(f.pending, squeeze(line))
			if len(f.pending) > 2 {
				f.pending = f.pending[len(f.pending)-2:]
			}
		} else if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "===") {
			f.pending = nil
		}
		return
	}
	f.count++
	if f.count == 1 {
		f.first = append(append([]string(nil), f.pending...), squeeze(line))
		f.open = !compileErr.MatchString(line) && !goPackage.MatchString(line) && !errorLine.MatchString(line)
	}
	f.pending = nil
}

// takes says the line is one more message line of the first failure: an indented line (a test's message, a nested
// subtest's --- FAIL), a TAP "#" line, or the first meaningful line after a panic. A stack trace is not one.
func (f *failures) takes(line string) bool {
	if f.count != 1 || len(f.first) > messageMax+1 {
		return false
	}
	if noise.MatchString(line) {
		return strings.TrimSpace(line) == "" // a blank line does not end it
	}
	if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "#") {
		f.first = append(f.first, squeeze(line))
		return true
	}
	if panicLine.MatchString(f.first[len(f.first)-1]) && len(f.first) == 1 && !strings.HasPrefix(line, "goroutine") {
		f.first = append(f.first, squeeze(line))
		return true
	}
	return false
}

// reason is the first failure with "(and N more)" for the rest, at most reasonBudget characters; the last meaningful
// lines of lines when no line marked a failure.
func (f *failures) reason(lines []string) string {
	if f.count == 0 {
		return reasonOf(lines)
	}
	more := ""
	if f.count > 1 {
		more = fmt.Sprintf(" (and %d more)", f.count-1)
	}
	text := strings.Join(f.first, " | ")
	if room := reasonBudget - utf8.RuneCountInString(more); utf8.RuneCountInString(text) > room {
		text = string([]rune(text)[:room-1]) + "…"
	}
	text += more
	return text
}

// squeeze is a line with its edges trimmed and each run of spaces one space.
func squeeze(line string) string { return strings.Join(strings.Fields(line), " ") }
