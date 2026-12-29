package declaration

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Change is one [[changes]]: a kind of change, by the files it touches, and what of the repo's check such a file can break.
// It is the one place where a repo says that a change needs less than everything. A file of no kind needs everything, so
// what is not said runs more, never less (internal/gate/needs.go).
type Change struct {
	Name   string   `toml:"name"`
	Files  []string `toml:"files"`  // patterns of paths from the root: * within a folder, ** across folders
	Checks []string `toml:"checks"` // the arguments scripts/check.sh runs with; an empty list says that no check reads such a file
}

// Holds says the file is of this kind: one of its patterns matches it.
func (c Change) Holds(file string) bool {
	return slices.ContainsFunc(c.Files, func(p string) bool { return pattern(p).MatchString(file) })
}

var globs = strings.NewReplacer(`\*\*/`, `(?:.*/)?`, `\*\*`, `.*`, `\*`, `[^/]*`, `\?`, `[^/]`)

func pattern(glob string) *regexp.Regexp {
	return regexp.MustCompile(`(?s)^` + globs.Replace(regexp.QuoteMeta(glob)) + `$`)
}

var checkName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*$`)

// checkChanges refuses a [[changes]] that does not say what it means: no name or one that two share, no files, a pattern that
// crate would read in another way than its writer, or no checks key, since "none" must be said. A kind that needs no check
// names its files: crate cannot see that a test reads one, so a file that nobody thought of must run everything.
func checkChanges(changes []Change) error {
	seen := map[string]bool{}
	for _, c := range changes {
		if c.Name == "" {
			return fmt.Errorf("crate.toml: a [[changes]] has no name")
		}
		if seen[c.Name] {
			return fmt.Errorf("crate.toml: two [[changes]] are named %s", c.Name)
		}
		seen[c.Name] = true
		if len(c.Files) == 0 {
			return fmt.Errorf("crate.toml: [[changes]] %s names no files", c.Name)
		}
		if c.Checks == nil {
			return fmt.Errorf("crate.toml: [[changes]] %s has no checks: name what scripts/check.sh runs for it, or checks = [] for nothing", c.Name)
		}
		for _, glob := range c.Files {
			if glob == "" || strings.HasPrefix(glob, "/") || strings.HasPrefix(glob, "./") || strings.HasSuffix(glob, "/") || strings.ContainsAny(glob, `[]{}\!`) {
				return fmt.Errorf("crate.toml: [[changes]] %s files %q: expected a path from the root, with *, ** or ? (a folder is folder/**)", c.Name, glob)
			}
			if first, _, _ := strings.Cut(glob, "/"); len(c.Checks) == 0 && strings.ContainsAny(first, "*?") {
				return fmt.Errorf("crate.toml: [[changes]] %s files %q: a kind with no checks must not take in a file that nobody thought of: name the folder or the file it starts with, such as docs/**/*.md or README.md", c.Name, glob)
			}
		}
		for _, check := range c.Checks {
			if !checkName.MatchString(check) {
				return fmt.Errorf("crate.toml: [[changes]] %s checks %q: expected an argument of scripts/check.sh, such as code", c.Name, check)
			}
		}
	}
	return nil
}
