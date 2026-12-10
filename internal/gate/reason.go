package gate

import (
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
	reason = reasonOf(t.segment)
	t.segment = nil
	return reason
}

// whole is the reason from the end of all the output.
func (t *lastLines) whole() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return reasonOf(t.all)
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
