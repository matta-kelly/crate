package declaration_test

import (
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/declaration"
)

// The files of a kind of change: what a pattern takes in. A wrong answer here skips a check.
func TestAKindOfChangeHoldsTheFilesItsPatternsName(t *testing.T) {
	for _, row := range []struct {
		files string
		file  string
		want  bool
	}{
		{`"**/*.md"`, "README.md", true},
		{`"**/*.md"`, "a/b/c.md", true},
		{`"**/*.md"`, "a/b/c.mdx", false},
		{`"**/*.md"`, "a/md", false},
		{`"**/*.md"`, "a/xmd", false},
		{`"**/*.md"`, "a.md/code.ts", false},
		{`"**/*.md"`, "a.md\ncode.ts", false},
		{`"*.md"`, "a/README.md", false},
		{`"docs/**"`, "docs/a/b.png", true},
		{`"docs/**"`, "mydocs/a", false},
		{`"nodes/*/releases/*"`, "nodes/one/releases/app", true},
		{`"nodes/*/releases/*"`, "nodes/one/two/releases/app", false},
		{`"nodes/*/releases/*"`, "nodes/one/releases/app/x", false},
		{`"v?.txt"`, "v1.txt", true},
		{`"v?.txt"`, "v/.txt", false},
	} {
		d, err := declaration.Parse([]byte("crate = \"5\"\n[[changes]]\nname = \"k\"\nfiles = [" + row.files + "]\nchecks = [\"code\"]\n"))
		if err != nil {
			t.Fatal(err)
		}
		if got := d.Changes[0].Holds(row.file); got != row.want {
			t.Errorf("files [%s] and %q: expected %v, got %v", row.files, row.file, row.want, got)
		}
	}
}

func TestAKindOfChangeThatDoesNotSayWhatItMeansIsRefused(t *testing.T) {
	for _, row := range []struct{ toml, says string }{
		{"files = [\"*.md\"]\nchecks = []", "has no name"},
		{"name = \"k\"\nchecks = []", "names no files"},
		{"name = \"k\"\nfiles = []\nchecks = []", "names no files"},
		{"name = \"k\"\nfiles = [\"*.md\"]", "has no checks"},
		{"name = \"k\"\nfiles = [\"/a.md\"]\nchecks = []", "a path from the root"},
		{"name = \"k\"\nfiles = [\"docs/\"]\nchecks = []", "a path from the root"},
		{"name = \"k\"\nfiles = [\"docs/**\", \"!docs/a.md\"]\nchecks = []", "a path from the root"},
		{"name = \"k\"\nfiles = [\"README.md\", \"**/*.md\"]\nchecks = []", "name the folder or the file"},
		{"name = \"k\"\nfiles = [\"*.md\"]\nchecks = []", "name the folder or the file"},
		{"name = \"k\"\nfiles = [\"*.{md,txt}\"]\nchecks = []", "a path from the root"},
		{"name = \"k\"\nfiles = [\"*.md\"]\nchecks = [\"--all\"]", "an argument of scripts/check.sh"},
		{"name = \"k\"\nfiles = [\"a.md\"]\nchecks = []\n[[changes]]\nname = \"k\"\nfiles = [\"b.md\"]\nchecks = []", "two [[changes]]"},
	} {
		if _, err := declaration.Parse([]byte("crate = \"5\"\n[[changes]]\n" + row.toml + "\n")); err == nil || !strings.Contains(err.Error(), row.says) {
			t.Errorf("%q: expected an error that says %q, got %v", row.toml, row.says, err)
		}
	}
}
