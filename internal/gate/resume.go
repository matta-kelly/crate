package gate

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/logs"
)

// Resume: what a stop of crate (a power cut, a kill) left half done. A change's ref, refs/queue/<sha>, is there from its push
// until its answer, so a stop between two steps leaves a ref that queue.json does not name, or a change of queue.json that main
// has. The worker looks for both as it starts, before it checks anything. What main has is finished: its copy, its version and
// its answer. What main has not, and the queue does not name, goes into the queue.

// errLeft: a change was taken out of the queue by its pusher, who deleted its ref, as resume looked at it.
var errLeft = errors.New("it left the queue")

// resume finishes or queues again what a stop left. What it cannot do now is there for the next start.
func (r *Repo) resume(out io.Writer) {
	main := r.main()
	waiting, err := r.queueRefs()
	if err != nil || main == "" {
		if err != nil {
			fmt.Fprintf(out, "crate: what a stop left: %v\n", err)
		}
		return
	}
	q, err := r.readQueue()
	if err != nil {
		fmt.Fprintf(out, "crate: what a stop left: %v\n", err)
		return
	}
	var landed []Entry
	as := map[string]string{}
	for _, sha := range waiting {
		at := position(q, sha)
		if commit := r.landedAs(sha, main); commit != "" {
			e := Entry{Sha: sha, At: r.pushed(sha), Branch: r.intakeBranch(sha)}
			if at >= 0 {
				e = q[at]
			}
			landed, as[sha] = append(landed, e), commit
			continue
		}
		if at >= 0 {
			continue
		}
		place, err := r.put(Entry{Sha: sha, At: r.pushed(sha), Branch: r.intakeBranch(sha)}, func(path string) error {
			if _, err := r.git("rev-parse", "--verify", "-q", queueRef(sha)); err != nil {
				return errLeft
			}
			return r.goOnLog(path)
		})
		if errors.Is(err, errLeft) {
			continue
		}
		if err != nil {
			fmt.Fprintf(out, "crate: %s is not in the queue, and does not go in: %v\n", short(sha), err)
			continue
		}
		appendTo(r.entryLog(sha), "crate: crate was stopped before it had its answer; it is in the queue again")
		fmt.Fprintf(out, "crate: %s was not in the queue, and is now, place %d\n", short(sha), place)
	}
	if len(landed) == 0 {
		return
	}
	err = r.changeQueue(func(q []Entry) ([]Entry, error) {
		return slices.DeleteFunc(q, func(e Entry) bool { return as[e.Sha] != "" }), nil
	})
	if err != nil {
		fmt.Fprintf(out, "crate: what a stop left: %v\n", err)
		return
	}
	fmt.Fprintf(out, "crate: on main with no answer: %s\n", strings.Join(shorts(shasOf(landed)), " "))
	entryLogs, closeLogs := r.entryLogs(shasOf(landed))
	r.publish(main, io.MultiWriter(out, entryLogs))
	closeLogs()
	for _, e := range landed {
		if strings.HasPrefix(lastLine(r.entryLog(e.Sha)), landedPrefix) { // stopped after its answer
			_, _ = r.git("update-ref", "-d", queueRef(e.Sha))
			continue
		}
		r.verdict(e, as[e.Sha], "", failure{})
	}
}

// queueRefs is each change that has its ref, the first pushed first.
func (r *Repo) queueRefs() ([]string, error) {
	refs, err := r.git("for-each-ref", "--format=%(refname:lstrip=2)", "refs/queue/")
	if err != nil {
		return nil, err
	}
	shas := lines(refs)
	slices.SortStableFunc(shas, func(a, b string) int { return r.pushed(a).Compare(r.pushed(b)) })
	return shas, nil
}

// stopped says that a change has its ref and is not in the queue q.
func (r *Repo) stopped(q []Entry) (bool, error) {
	shas, err := r.queueRefs()
	return slices.ContainsFunc(shas, func(sha string) bool { return position(q, sha) < 0 }), err
}

// landedAs is the main commit that a change landed as, or "" when main has not what it changes. refs/landed alone does not
// say it: a change that landed and was reverted has one, and may be sent again.
func (r *Repo) landedAs(sha, main string) string {
	as, err := r.git("rev-parse", "--verify", "-q", landedRef(sha))
	if err == nil {
		merged, err := r.git("merge-tree", "--write-tree", main, sha)
		if tree, terr := r.git("rev-parse", main+"^{tree}"); err == nil && terr == nil && merged == tree {
			return as
		}
	}
	if _, err := r.git("merge-base", "--is-ancestor", sha, main); err == nil {
		return sha
	}
	return ""
}

// pushed is when a change's ref was written, which is when it was pushed; now, when git keeps it in no file of its own.
func (r *Repo) pushed(sha string) time.Time {
	if info, err := os.Stat(filepath.Join(r.Bare, queueRef(sha))); err == nil {
		return info.ModTime().UTC()
	}
	return time.Now().UTC()
}

// intakeBranch is the branch on the repo's GitHub copy whose head a change is, "" for a person's.
func (r *Repo) intakeBranch(sha string) string {
	refs, _ := r.git("for-each-ref", "--count=1", "--points-at", sha, "--format=%(refname:lstrip=2)", "refs/intake/")
	return refs
}

// goOnLog makes a change's log, or leaves the one it has to go on, which who waits for it reads. One that ends in an answer
// is of a try before this one, and starts anew.
func (r *Repo) goOnLog(path string) error {
	if last := lastLine(path); strings.HasPrefix(last, landedPrefix) || strings.HasPrefix(last, notLandedPrefix) {
		return logs.Create(path)
	}
	f, err := logs.Open(path)
	if err != nil {
		return err
	}
	return f.Close()
}
