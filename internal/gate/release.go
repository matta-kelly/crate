package gate

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/matta-kelly/crate/internal/record"
)

// Release: every green main that changed a package's files since its last version, and whose commits ask a bump, is a
// version of that package, read from the commit types (Conventional Commits 1.0) as semver (SemVer 2.0). The tag is
// the truth, never committed back.
// crate.toml's ship names how a version ships; a repo that names none has no versions. packages names the package
// folders, "." when it names none. The package at "." is tagged v<version>; one in a folder <folder>-v<version>. A
// package's commits are the ones that touch its folder, and, for ".", touch no other package's folder.

var (
	breaking = regexp.MustCompile(`^[a-z]+(\([^)]*\))?!:`)
	footer   = regexp.MustCompile(`(?m)^BREAKING[ -]CHANGE:`)
	feat     = regexp.MustCompile(`^feat(\([^)]*\))?:`)
	fixPerf  = regexp.MustCompile(`^(fix|perf)(\([^)]*\))?:`)
)

// Bump is the bump the commits ask for, from their subjects and bodies. The strongest wins: major for a breaking
// change (a ! after the type, or a BREAKING CHANGE: footer), minor for feat, patch for fix or perf, "" for none.
func Bump(subjects, bodies []string) string {
	for _, s := range subjects {
		if breaking.MatchString(s) {
			return "major"
		}
	}
	for _, b := range bodies {
		if footer.MatchString(b) {
			return "major"
		}
	}
	for _, s := range subjects {
		if feat.MatchString(s) {
			return "minor"
		}
	}
	for _, s := range subjects {
		if fixPerf.MatchString(s) {
			return "patch"
		}
	}
	return ""
}

// NextVersion is the version after v (major.minor.patch) for the bump. Before 1.0.0, each bump moves down one place,
// as npm's caret reads a 0.x version: a breaking change bumps minor, and feat bumps patch.
func NextVersion(v, bump string) string {
	parts := strings.SplitN(v, ".", 3)
	n := make([]int, 3)
	for i := range parts {
		n[i], _ = strconv.Atoi(parts[i])
	}
	if n[0] == 0 {
		switch bump {
		case "major":
			bump = "minor"
		case "minor":
			bump = "patch"
		}
	}
	switch bump {
	case "major":
		return fmt.Sprintf("%d.0.0", n[0]+1)
	case "minor":
		return fmt.Sprintf("%d.%d.0", n[0], n[1]+1)
	default:
		return fmt.Sprintf("%d.%d.%d", n[0], n[1], n[2]+1)
	}
}

// Release tags commit, main when it is "", with each package's next version, and copies the version tags to
// github. It holds the release lock, not the check's, so a push never waits on another's release.
func (r *Repo) Release(commit string, out io.Writer) {
	unlock, err := r.lock("release.lock")
	if err != nil {
		return
	}
	defer unlock()
	main := commit
	if main == "" {
		main = r.main()
	}
	if main == "" {
		return
	}
	decl := r.declarationAt(main)
	if len(decl.Images) > 0 {
		if err := r.StartImages(); err != nil {
			fmt.Fprintf(out, "crate: the images' publish did not start: %v; crate apply starts it again\n", err)
		}
	}
	// An app's image has no version: its tag is a build number, and it publishes from a process of its own (ship.go).
	if decl.Publishes() {
		if err := r.StartShip(); err != nil {
			fmt.Fprintf(out, "crate: the apps' publish did not start: %v; crate apply starts it again\n", err)
		} else {
			fmt.Fprintf(out, "crate: %s's apps publish in the background; each pin line goes to %s and the record\n", short(main), r.state("ship", "run.log"))
		}
	}
	if decl.Ship == "" {
		return
	}
	packages := decl.PackageList()
	for _, pkg := range packages {
		version, last, err := r.nextVersion(main, pkg, packages)
		if err != nil {
			fmt.Fprintf(out, "crate: %s has no %s<version> tag to count from; set its first version on the server: %s\n",
				pkg, tagPrefix(pkg), r.FirstVersionCommand(tagPrefix(pkg)+"<version>"))
			r.begin(record.LayerRelease, "", main, nil).End(record.Error, record.Detail{App: r.packageApp(pkg), FailedCheck: "tag",
				Reason: fmt.Sprintf("%s has no %s<version> tag to count from; set its first version on the server: %s",
					pkg, tagPrefix(pkg), r.FirstVersionCommand(tagPrefix(pkg)+"<version>"))})
			continue
		}
		if version == "" {
			continue
		}
		if _, err := r.git("tag", version, main); err != nil {
			fmt.Fprintf(out, "crate: %v\n", err)
			continue
		}
		fmt.Fprintf(out, "crate: %s is %s, after %s\n", pkg, version, last)
		r.begin(record.LayerRelease, "", main, nil).End(record.Pass, record.Detail{App: r.packageApp(pkg), Version: version})
	}
	if len(decl.Artifacts) > 0 {
		if err := r.StartArtifacts(); err != nil {
			fmt.Fprintf(out, "crate: the artifacts' publish did not start: %v; crate apply starts it again\n", err)
		}
	}
	if !r.hasGithub() {
		return
	}
	for _, pkg := range packages {
		prefix := tagPrefix(pkg)
		if err := r.copyTags(prefix); err != nil {
			r.begin(record.LayerRelease, "", main, nil).End(record.Error, record.Detail{App: r.packageApp(pkg), FailedCheck: "copy tags",
				Reason: "the copy of the " + prefix + " tags to github failed: " + err.Error() + "; the next green main copies again"})
			fmt.Fprintln(out, "crate: the copy of the version tags to github failed; the next green main copies again")
		}
	}
	// An npm version publishes from its GitHub release, which carries the package its check packed (npm.go).
	if decl.Ship == ShipNpm {
		if err := r.StartNpm(); err != nil {
			fmt.Fprintf(out, "crate: the npm release did not start: %v; crate apply starts it again\n", err)
		}
	}
}

// copyTags pushes to github each version tag with prefix that github does not have, oldest first, one tag a push, so
// one a failed copy left behind goes with the next. GitHub makes no push event for a push of more than three tags, so
// a push of several would start none of the repo's workflows on a tag.
func (r *Repo) copyTags(prefix string) error {
	local, err := r.git("for-each-ref", "--sort=v:refname", "--format=%(refname)", "refs/tags/"+prefix+"[0-9]*")
	if err != nil {
		return err
	}
	remote, err := r.git("ls-remote", "--tags", "--refs", "github", "refs/tags/"+prefix+"*")
	if err != nil {
		return err
	}
	has := map[string]bool{}
	for _, line := range lines(remote) {
		if _, ref, ok := strings.Cut(line, "\t"); ok {
			has[ref] = true
		}
	}
	for _, ref := range lines(local) {
		if has[ref] {
			continue
		}
		if _, err := r.git("push", "-q", "github", ref+":"+ref); err != nil {
			return err
		}
	}
	return nil
}

// packageApp is the name a package's versions carry on the record: the repo's for the package at ".", else its folder.
func (r *Repo) packageApp(pkg string) string {
	if pkg == "." {
		return r.Name()
	}
	return pkg
}

// tagPrefix is what a package's version tags start with: v for the package at ".", <folder>-v for one in a folder.
func tagPrefix(pkg string) string {
	if pkg == "." {
		return "v"
	}
	return pkg + "-v"
}

// nextVersion is the version tag commit makes of pkg, one of packages, with the last version tag it counts from: ""
// when its files are as that version left them, or its commits ask no bump. An error is a package with no version tag
// to count from. A check asks it of its run's tip, which the land makes main, so it builds what the release tags.
func (r *Repo) nextVersion(commit, pkg string, packages []string) (version, last string, err error) {
	prefix := tagPrefix(pkg)
	paths := []string{pkg}
	if pkg == "." {
		for _, other := range packages {
			if other != "." {
				paths = append(paths, ":(exclude)"+other)
			}
		}
	}
	last, err = r.git("describe", "--tags", "--abbrev=0", "--match", prefix+"[0-9]*", commit)
	if err != nil {
		return "", "", err
	}
	// A package whose files are as its last version left them is no new version, whatever its commits say: a red
	// change and its revert ask a bump between them, and change nothing.
	if _, err := r.git(append([]string{"diff", "--quiet", last, commit, "--"}, paths...)...); err == nil {
		return "", last, nil
	}
	rng := last + ".." + commit
	subjects, _ := r.git(append([]string{"log", "--format=%s", rng, "--"}, paths...)...)
	bodies, _ := r.git(append([]string{"log", "--format=%b%x00", rng, "--"}, paths...)...)
	bump := Bump(lines(subjects), strings.Split(bodies, "\x00"))
	if bump == "" {
		return "", last, nil
	}
	return prefix + NextVersion(strings.TrimPrefix(last, prefix), bump), last, nil
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
