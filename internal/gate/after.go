package gate

import (
	"fmt"
	"io"
)

// A main is green once it passed every set it has: the gate's, and postsubmit's when the repo names one. Only a green
// main is published, so GitHub, and everything that builds or deploys from it, never sees a main postsubmit failed.

// after is what follows a move of main to commit. A repo with no postsubmit is green as it lands, and is published now;
// one with postsubmit starts it, and its run publishes main once it is green (Postsubmit). A run whose changes needed no
// check, on a main that is green, needs no postsubmit either: main is green as it lands. It says whether that was so.
func (r *Repo) after(rn *run, out io.Writer) (skipped bool) {
	commit := rn.tip
	if r.PostsubmitOf(commit) == "" {
		r.publish(commit, out)
		return false
	}
	if rn.skipped != "" {
		// a postsubmit that runs holds the lock, and then the main it started from is not green yet
		if unlock, free, err := r.tryLock("postsubmit.lock"); err == nil && free {
			green := r.greenMain() == rn.base
			if green {
				fmt.Fprintf(out, "crate: postsubmit does not run: %s was green, and the change needs no check\n", short(rn.base))
				r.green(commit, out)
			}
			unlock()
			if green {
				return true
			}
		}
	}
	if err := r.startPostsubmit(); err != nil {
		fmt.Fprintf(out, "crate: postsubmit did not start: %v\n", err)
		return false
	}
	fmt.Fprintf(out, "crate: postsubmit runs %s in the background; GitHub gets main when it passes, and red reverts it through the queue\n", short(commit))
	return false
}

// publish is what follows a green main: the copy to GitHub, the release, and the dev image's :main moved to its own
// (cache.go). A failed copy leaves GitHub's main where it was, and the next green main copies again.
func (r *Repo) publish(commit string, out io.Writer) {
	if r.CopyMain(commit) != nil {
		fmt.Fprintln(out, "crate: the copy to github failed; the next green main copies again")
	}
	r.Release(commit, out)
	if err := r.StartCache(); err != nil {
		fmt.Fprintf(out, "crate: the dev image cache did not start: %v\n", err)
	}
}
