package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/matta-kelly/crate/internal/logs"
)

// What became of a change, for who sent it: read from the logs of its repo, which the people on the server's machine can
// read, as the bare repo and its record are the account's that has them.

const failedPrefix = "crate: it failed at "

// tellQueue writes the changes of the queue beside their logs, in order, each with the run that checks it now. It is for
// who asks, so a machine that has no place for the logs loses nothing of the queue by it.
func (r *Repo) tellQueue(q []Entry) {
	text := ""
	for _, e := range q {
		text += e.Sha
		if e.Slot != nil {
			text += " checked"
		}
		text += "\n"
	}
	path := filepath.Join(r.outputDir(), "queue")
	if logs.Create(path+".new") == nil && os.WriteFile(path+".new", []byte(text), logs.FileMode) == nil {
		_ = os.Rename(path+".new", path)
	}
}

// Said is what the logs of a repo say of a change that was sent to it, on one line: its place in the queue, or its verdict
// and why. "" when they say nothing of it, as on a machine that is not the server's.
func Said(repo, sha string) string {
	log := filepath.Join(logs.Dir(repo), "land-"+sha+".log")
	text, err := os.ReadFile(log)
	if err != nil {
		return ""
	}
	failed, checked := "", false
	for line := range strings.Lines(string(text)) {
		line = strings.TrimSpace(line)
		if as, is := strings.CutPrefix(line, landedPrefix); is {
			_, as, _ = strings.Cut(as, " as ")
			return "landed as " + as
		}
		if why, is := strings.CutPrefix(line, notLandedPrefix); is {
			if failed != "" {
				return "was refused at " + failed + ". All of it: " + log
			}
			return "was refused: " + why + ". All of it: " + log
		}
		if at, is := strings.CutPrefix(line, failedPrefix); is {
			failed = at
		}
	}
	queue, _ := os.ReadFile(filepath.Join(logs.Dir(repo), "queue"))
	place, all := 0, strings.Split(strings.TrimSpace(string(queue)), "\n")
	for i, line := range all {
		if of, now, _ := strings.Cut(line, " "); of == sha {
			place, checked = i+1, now != ""
		}
	}
	switch {
	case place == 0: // a worker of an older crate writes no list
		return "is in the queue"
	case checked:
		return fmt.Sprintf("is in the queue, place %d of %d, and is checked now", place, len(all))
	}
	return fmt.Sprintf("is in the queue, place %d of %d", place, len(all))
}
