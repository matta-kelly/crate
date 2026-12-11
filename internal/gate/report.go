package gate

import (
	"io"
	"os"
	"strings"

	"github.com/matta-kelly/crate/internal/github"
	"github.com/matta-kelly/crate/internal/logs"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/status"
)

// report writes a change's state on the repo's GitHub copy as crate's commit status, for a change from the intake,
// and records the post as a status run: pass with the state, or error with why. A post that passes is kept as the
// change's shown state (queue/<sha>.status), so the intake can tell a status GitHub does not show yet. It never fails
// its caller: the change is decided as if no post had been tried. A change with no branch (a person's, a revert) gets
// none.
func (r *Repo) report(e Entry, state, description string) {
	if e.Branch == "" {
		return
	}
	rec := r.begin(record.LayerStatus, "", e.Sha, nil)
	url, err := r.git("remote", "get-url", "github")
	if err == nil {
		var repo string
		if repo, err = status.Repo(url); err == nil {
			err = status.Post(repo, e.Sha, state, description)
		}
	}
	if err != nil {
		rec.End(record.Error, record.Detail{Branch: e.Branch, FailedCheck: "post", Reason: err.Error()})
		return
	}
	if logs.MkdirAll(r.state("queue")) == nil {
		_ = os.WriteFile(r.shownFile(e.Sha), []byte(state+"\n"), 0o644)
	}
	rec.End(record.Pass, record.Detail{Branch: e.Branch})
}

// shownFile holds the last state report posted on a change.
func (r *Repo) shownFile(sha string) string { return r.state("queue", sha+".status") }

// show makes GitHub show state on a change from the intake: it posts it unless it is the last state posted on it.
// So a post that failed, or a verdict given before crate posted statuses, is posted by the next crate apply, and a
// status GitHub shows already is not posted again. With no App login it posts nothing: the change's first post recorded
// that.
func (r *Repo) show(e Entry, state, description string) {
	if shown, err := os.ReadFile(r.shownFile(e.Sha)); err == nil && strings.TrimSpace(string(shown)) == state {
		return
	}
	if !github.HasApp() {
		return
	}
	r.report(e, state, description)
}

// held is the state and description of a change the queue holds or held, from its log: its verdict, or pending while
// it waits. It is what the change's own posts were (verdictAs, Intake).
func (r *Repo) held(sha string) (state, description string) {
	line := lastLine(r.entryLog(sha))
	switch {
	case strings.HasPrefix(line, landedPrefix):
		return status.Success, strings.TrimPrefix(line, "crate: ")
	case strings.HasPrefix(line, notLandedPrefix+"error: "):
		return status.Error, strings.TrimPrefix(line, "crate: ")
	case strings.HasPrefix(line, notLandedPrefix):
		return status.Failure, strings.TrimPrefix(line, "crate: ")
	}
	return status.Pending, "in crate's queue"
}

// lastLine is the last line of the file at path, read from its end, or "" when there is none.
func lastLine(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const most = 64 << 10 // a verdict line is short; the check's output before it can be long
	if info, err := f.Stat(); err == nil && info.Size() > most {
		_, _ = f.Seek(-most, io.SeekEnd)
	}
	data, _ := io.ReadAll(f)
	text := strings.TrimRight(string(data), "\n")
	return text[strings.LastIndexByte(text, '\n')+1:]
}
