package gate

import (
	"fmt"
	"io"
)

// publish is what follows a move of main to commit: the copy to GitHub, the release, and the dev image's :main moved to its
// own (cache.go). A failed copy leaves GitHub's main where it was, and the next main copies again.
func (r *Repo) publish(commit string, out io.Writer) {
	if r.CopyMain(commit) != nil {
		fmt.Fprintln(out, "crate: the copy to github failed; the next main copies again")
	}
	r.Release(commit, out)
	if err := r.StartCache(); err != nil {
		fmt.Fprintf(out, "crate: the dev image cache did not start: %v\n", err)
	}
}
