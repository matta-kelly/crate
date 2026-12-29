package gate

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/matta-kelly/crate/internal/declaration"
)

// What a run needs is read from the files its changes touch, by the kinds of change the repo names in crate.toml
// ([[changes]]). Each file needs what every kind that holds it asks for, and the run what all its files need. Everything is
// the answer whenever crate is not sure: a file of no kind, one it cannot read as a plain file, or a git that did not say.

// need is what a run needs of the repo's check. The zero need is everything.
type need struct {
	less   bool     // only checks, and with none of them, nothing at all
	checks []string // the arguments of scripts/check.sh
	why    string   // of everything: what asks for it; of nothing: the files and their kinds
}

func (n need) nothing() bool { return n.less && len(n.checks) == 0 }

// needsOf is what the commits from base to tip, the HEAD of the checkout dir, need.
func (r *Repo) needsOf(dir, base, tip string, decl declaration.Declaration) need {
	if len(decl.Changes) == 0 || base == "" {
		return need{}
	}
	files, err := touched(dir, base, tip)
	if err != nil {
		return need{why: "crate cannot tell what it changes: " + firstLine(err)}
	}
	if len(files) == 0 {
		return need{why: "it changes no file"}
	}
	shared := append([]string{declaration.File, "scripts/check.sh", workflowsDir, decl.Services, decl.Dev.Containerfile, ".crate/Containerfile"}, decl.Dev.Inputs...)
	n := need{less: true}
	var kinds, alone []string // the kinds of its files, and the files that need no check
	for _, f := range files {
		if !f.plain {
			return need{why: f.path + " is a link, a program or a submodule"}
		}
		if within(shared, f.path) {
			return need{why: f.path + " is what every check stands on"}
		}
		held, checks := false, []string(nil)
		for _, c := range decl.Changes {
			if c.Holds(f.path) {
				held, checks = true, append(checks, c.Checks...)
				kinds = append(kinds, c.Name)
			}
		}
		if !held {
			return need{why: f.path + " is in no [[changes]]"}
		}
		if len(checks) == 0 {
			alone = append(alone, f.path)
		}
		n.checks = append(n.checks, checks...)
	}
	// "no check reads it" is not so of a file that something is built from: what ships is what was tested
	for _, f := range alone {
		if of := builtFrom(decl, f); of != "" {
			return need{why: f + " is an input of " + of}
		}
	}
	n.checks = unique(n.checks)
	if n.nothing() {
		if decl.Ship != "" {
			for _, pkg := range decl.PackageList() {
				if version, _, err := r.nextVersion(tip, pkg, decl.PackageList()); err != nil || version != "" {
					return need{why: "it may make a version of " + r.packageApp(pkg)}
				}
			}
		}
		n.why = fmt.Sprintf("%s: [[changes]] %s", some(alone), strings.Join(unique(kinds), ", "))
	}
	return n
}

// builtFrom is the app or the declared image that has the file as an input, "" for none.
func builtFrom(decl declaration.Declaration, file string) string {
	for _, a := range decl.Apps {
		if within(a.Inputs(), file) {
			return "the app " + a.Name
		}
	}
	for _, img := range decl.Images {
		if within(img.Inputs, file) {
			return "the image " + path.Base(img.Publish)
		}
	}
	return ""
}

// within says one of the paths is the file, or a folder that holds it.
func within(paths []string, file string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		if p == "" {
			return false
		}
		p = path.Clean(p)
		return p == "." || p == file || strings.HasPrefix(file, p+"/")
	})
}

type touchedFile struct {
	path  string
	plain bool // before and after, a file that is no link, no program and no submodule, or not there
}

// touched is each file that a commit from base to tip touches: one that is deleted, and one that is renamed at both of its
// paths. It asks each commit, not only the two ends, since a version and a build number are made of the commits.
func touched(dir, base, tip string) ([]touchedFile, error) {
	out, err := work(dir, "log", "-m", "--format=", "--raw", "-z", "--no-abbrev", "--no-renames", "--ignore-submodules=none", base+".."+tip)
	if err != nil {
		return nil, err
	}
	var files []touchedFile
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); i++ {
		head := strings.TrimSpace(parts[i])
		if head == "" {
			continue
		}
		// :<mode before> <mode after> <blob before> <blob after> <status>, then the path
		fields := strings.Fields(head)
		if len(fields) != 5 || !strings.HasPrefix(head, ":") || i+1 == len(parts) || parts[i+1] == "" {
			return nil, fmt.Errorf("git log said %q", head)
		}
		i++
		plain := func(mode string) bool { return mode == "100644" || mode == "000000" }
		files = append(files, touchedFile{path: parts[i], plain: plain(fields[0][1:]) && plain(fields[1])})
	}
	return files, nil
}

// some is the first files of the list, and how many more there are.
func some(files []string) string {
	files = unique(files)
	if more := len(files) - 3; more > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(files[:3], ", "), more)
	}
	return strings.Join(files, ", ")
}

// unique is the values in order, each once.
func unique(values []string) []string {
	var once []string
	for _, v := range values {
		if !slices.Contains(once, v) {
			once = append(once, v)
		}
	}
	return once
}
