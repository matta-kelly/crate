package gate

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/declaration"
)

// A check builds and plays each app whose inputs the run's changes touch: its folder, its build, crate.toml and the
// shared paths it names. With no base, every app; an app of the workspace alone, with nothing to build, never.
func TestACheckRunsTheAppsTheChangesTouch(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t",
			"GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(files ...string) {
		t.Helper()
		for _, f := range files {
			if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, f), []byte(f+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	decl := declaration.Declaration{Apps: []declaration.App{
		{Name: "site", Folder: "site", Shared: []string{"lib"}},
		{Name: "api", Folder: "api", Build: "api.Containerfile"},
		{Name: "dev-only", Folder: "dev-only"},
	}}
	git("init", "-q", "-b", "main")
	write("crate.toml", "site/Containerfile", "site/app.yaml", "api.Containerfile", "api/app.yaml", "dev-only/app.yaml", "lib/a", "README.md")
	git("add", "-A")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")

	for _, row := range []struct {
		name  string
		files []string
		want  []string
	}{
		{"a change outside every app", []string{"README.md"}, nil},
		{"a shared path", []string{"lib/a"}, []string{"site"}},
		{"an app's named build", []string{"api.Containerfile"}, []string{"api"}},
		{"an app's folder", []string{"dev-only/app.yaml", "site/app.yaml"}, []string{"site"}},
		{"crate.toml", []string{"crate.toml"}, []string{"site", "api"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			git("reset", "-q", "--hard", base)
			for _, f := range row.files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte("changed\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git("commit", "-qam", row.name)
			got, err := changedApps(dir, base, decl)
			if err != nil || !slices.Equal(got, row.want) {
				t.Errorf("expected %v, got %v, %v", row.want, got, err)
			}
		})
	}
	if got, err := changedApps(dir, "", decl); err != nil || !slices.Equal(got, []string{"site", "api"}) {
		t.Errorf("no base: expected every app with a build, got %v, %v", got, err)
	}
}
