package gate

import (
	"fmt"
	"os"
	"strings"
)

// tree is a run's tree as build made it.
type tree struct {
	tip  string
	in   []Entry           // the changes on it, in order
	out  map[string]string // the changes that leave the queue, and why
	off  map[string]string // the changes that do not apply on main, and where: they leave the queue too (offMain)
	wait string            // the change the tree stops before, as it waits for the changes ahead of it; "" when none
	why  string            // why it waits
}

// build makes a run's tree in its checkout dir: base, then each change on top, in order. A change whose commit is on
// the tip already moves the tip to it. Any other has its own commits rebased onto the tip, its author kept and crate
// the committer, and a commit the tip holds already dropped, as git rebase drops one. onMain says base is main, with
// no run ahead. A change that does not apply on main alone leaves, with where it does not (offMain). A change that
// does not apply on a change ahead of it, in this tree or in a run ahead, may apply once that change lands or leaves,
// so its verdict waits, as a merge queue reports a conflict only on the branch's own tip: the tree stops before it,
// and the rest wait too.
func (r *Repo) build(dir, base string, onMain bool, changes []Entry) (tree, error) {
	t := tree{tip: base, out: map[string]string{}, off: map[string]string{}}
	if err := r.worktree(dir); err != nil {
		return tree{}, err
	}
	if o, err := work(dir, "checkout", "-q", "-f", "--detach", base); err != nil {
		return tree{}, fmt.Errorf("checkout %s: %s", short(base), o)
	}
	_, _ = work(dir, "clean", "-q", "-fdx", "-e", "node_modules")
	host, _ := os.Hostname()
	ident := []string{"-c", "user.name=crate", "-c", "user.email=crate@" + host}
	for _, c := range changes {
		from, err := work(dir, "merge-base", c.Sha, t.tip)
		if err != nil {
			t.out[c.Sha] = "it shares no history with main"
			continue
		}
		if from == t.tip {
			if o, err := work(dir, "checkout", "-q", "--detach", c.Sha); err != nil {
				return tree{}, fmt.Errorf("checkout %s: %s", short(c.Sha), o)
			}
		} else if o, err := work(dir, append(ident, "rebase", "-q", "--onto", t.tip, from, c.Sha)...); err != nil {
			files, _ := work(dir, "diff", "--name-only", "--diff-filter=U")
			_, _ = work(dir, "rebase", "--abort")
			_, _ = work(dir, "checkout", "-q", "-f", "--detach", t.tip)
			where := ": " + firstOf(o)
			if files != "" {
				where = " (" + strings.ReplaceAll(files, "\n", ", ") + ")"
			}
			if onMain && len(t.in) == 0 {
				t.off[c.Sha] = where
				continue
			}
			t.wait = c.Sha
			t.why = "it does not apply on the changes ahead of it" + where + "; it waits for them to land or leave"
			return t, nil
		}
		if t.tip, err = work(dir, "rev-parse", "HEAD"); err != nil {
			return tree{}, err
		}
		t.in = append(t.in, c)
	}
	return t, nil
}

func firstOf(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
