package gate

import (
	"fmt"
	"io"
	"strings"

	"github.com/matta-kelly/crate/internal/record"
)

// publish is what follows a move of main to commit: the copy to GitHub, the release, and the dev image's :main moved to its
// own (cache.go). A failed copy leaves GitHub's main where it was, and the next main or crate apply copies again (CatchUp).
func (r *Repo) publish(commit string, out io.Writer) {
	if r.CopyMain(commit) != nil {
		fmt.Fprintln(out, "crate: the copy to github failed; crate apply copies again")
	}
	r.Release(commit, out)
	if err := r.StartCache(); err != nil {
		fmt.Fprintf(out, "crate: the dev image cache did not start: %v\n", err)
	}
}

// CatchUp copies to GitHub what it missed: main, when GitHub's is behind it, and each version tag it has not. crate apply
// runs it, so what landed while GitHub was down goes out with no other land. It asks first, so with nothing missed it copies
// nothing and records nothing. A main of GitHub's with a commit that main has not is left as it is, and said. While a
// release runs, that one copies.
func (r *Repo) CatchUp(out io.Writer) {
	if !r.hasGithub() {
		return
	}
	unlock, free, err := r.tryLock("release.lock")
	if err != nil || !free {
		if err != nil {
			fmt.Fprintf(out, "crate: %s: %v\n", r.Name(), err)
		}
		return
	}
	defer unlock()
	main := r.main() // under the lock, so no copy of a newer main went before this one
	if main == "" {
		return
	}
	theirs, err := r.git("ls-remote", "--refs", "github", "refs/heads/main")
	if err != nil {
		fmt.Fprintf(out, "crate: %s: GitHub does not say what it has: %v\n", r.Name(), err)
		return
	}
	theirs, _, _ = strings.Cut(theirs, "\t")
	if theirs != main {
		if theirs != "" {
			if _, err := r.git("merge-base", "--is-ancestor", theirs, main); err != nil {
				fmt.Fprintf(out, "crate: %s: GitHub's main %s is not on main here, so crate copies nothing over it\n", r.Name(), short(theirs))
				return
			}
		}
		if err := r.copyMain(main); err != nil {
			fmt.Fprintf(out, "crate: %s: the copy to github failed: %v; the next crate apply copies again\n", r.Name(), err)
			return
		}
		fmt.Fprintf(out, "crate: %s: GitHub's main was behind; it is %s now\n", r.Name(), short(main))
	}
	if decl := r.declarationAt(main); decl.Ship != "" {
		r.copyVersions(main, decl.PackageList(), out)
	}
}

// copyVersions copies each package's version tags that GitHub has not. A copy that fails is on the record.
func (r *Repo) copyVersions(main string, packages []string, out io.Writer) {
	for _, pkg := range packages {
		prefix := tagPrefix(pkg)
		if err := r.copyTags(prefix); err != nil {
			r.begin(record.LayerRelease, "", main, nil).End(record.Error, record.Detail{App: r.packageApp(pkg), FailedCheck: "copy tags",
				Reason: "the copy of the " + prefix + " tags to github failed: " + err.Error() + "; crate apply copies again"})
			fmt.Fprintf(out, "crate: %s: the copy of the version tags to github failed; crate apply copies again\n", r.Name())
		}
	}
}
