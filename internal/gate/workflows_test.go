package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/fault"
)

// the publish-only shape: a tarball crate made, downloaded from the release and published by npm, with provenance
const publishWorkflow = `name: publish
on:
  release:
    types: [published]
permissions:
  contents: read
jobs:
  publish:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      id-token: write
    steps:
      - uses: actions/setup-node@49933ea5288caeca8642d1e84afbd3f7d6820020 # v4.4.0
        with:
          node-version: 24
      - run: gh release download "$TAG" --repo "$GITHUB_REPOSITORY" --pattern '*.tgz'
        env:
          GH_TOKEN: ${{ github.token }}
          TAG: ${{ github.event.release.tag_name }}
      - run: |
          # the tarball crate packed in its check
          npm publish ./*.tgz \
            --provenance
`

// A workflow is publish-only when each step is actions/setup-node, gh release download of a release's files, or npm
// publish of a .tgz; anything that checks out, builds, installs or checks is not.
func TestOnlyAPublishOnlyWorkflowPasses(t *testing.T) {
	steps := func(s string) string {
		return "on: push\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n" + s
	}
	rows := []struct {
		name, workflow, why string // why: a part of the reason, "" for publish-only
	}{
		{"the publish-only shape", publishWorkflow, ""},
		{"a checkout", steps("      - uses: actions/checkout@v4\n"), "uses actions/checkout@v4"},
		{"a check", steps("      - run: scripts/check.sh all\n"), "runs scripts/check.sh all"},
		{"an install", steps("      - run: npm ci\n"), "runs npm ci"},
		{"npm publish of the folder packs and builds", steps("      - run: npm publish --provenance\n"), "publishes no .tgz"},
		{"a second command on the line", steps("      - run: npm publish a.tgz && npm test\n"), "more than one command"},
		{"a command substitution", steps("      - run: npm publish $(npm pack)\n"), "more than one command"},
		{"the source archive", steps("      - run: gh release download v1 --archive=tar.gz\n"), "downloads the source"},
		{"a shell of its own", steps("      - run: npm publish a.tgz\n        shell: bash -c 'npm ci; {0}'\n"), "shell of its own"},
		{"a default shell", "defaults:\n  run:\n    shell: python\n" + steps("      - run: npm publish a.tgz\n"), "shell of its own"},
		{"a reusable workflow", "on: push\njobs:\n  a:\n    uses: o/r/.github/workflows/ci.yml@main\n", "calls the workflow"},
		{"a step that does nothing", steps("      - name: nothing\n"), "neither uses an action nor runs"},
		{"not YAML", "jobs: [", "not YAML"},
	}
	for _, row := range rows {
		got := publishOnly([]byte(row.workflow))
		switch {
		case row.why == "" && got != "":
			t.Errorf("%s: expected publish-only, got %q", row.name, got)
		case row.why != "" && !strings.Contains(got, row.why):
			t.Errorf("%s: expected a reason with %q, got %q", row.name, row.why, got)
		}
	}
}

// The run's changes are what the rule reads: a workflow added or changed that builds is refused, as the change's own
// fault; the publish-only shape, a workflow deleted, and one the changes leave as it is pass.
func TestARunThatAddsAWorkflowThatBuildsIsRefused(t *testing.T) {
	f := newFixture(t, "")
	f.git(f.client, "checkout", "-q", "main")
	commit := func(files map[string]string, remove ...string) (base, head string) {
		base = f.git(f.client, "rev-parse", "HEAD")
		for path, body := range files {
			f.write(path, body)
		}
		for _, path := range remove {
			f.git(f.client, "rm", "-q", path)
		}
		f.git(f.client, "add", "-A")
		f.git(f.client, "commit", "-qm", "change")
		return base, f.git(f.client, "rev-parse", "HEAD")
	}
	if err := os.MkdirAll(filepath.Join(f.client, ".github", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	build := "on: push\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - run: npm test\n"

	base, _ := commit(map[string]string{".github/workflows/publish.yml": publishWorkflow})
	if err := checkWorkflows(f.client, base); err != nil {
		t.Errorf("the publish-only shape added: expected it to pass, got %v", err)
	}
	base, _ = commit(map[string]string{".github/workflows/ci.yaml": build})
	err := checkWorkflows(f.client, base)
	if !fault.IsChange(err) || !strings.Contains(err.Error(), ".github/workflows/ci.yaml does more than publish") {
		t.Errorf("a workflow that tests added: expected the change refused, got %v", err)
	}
	base, _ = commit(map[string]string{"file": "two\n"})
	if err := checkWorkflows(f.client, base); err != nil {
		t.Errorf("a change that leaves the workflows as they are: expected it to pass, got %v", err)
	}
	base, _ = commit(map[string]string{".github/workflows/publish.yml": publishWorkflow + "      - run: npm ci\n"})
	if err := checkWorkflows(f.client, base); !fault.IsChange(err) {
		t.Errorf("the publish workflow changed to install: expected the change refused, got %v", err)
	}
	base, _ = commit(nil, ".github/workflows/ci.yaml")
	if err := checkWorkflows(f.client, base); err != nil {
		t.Errorf("a workflow deleted: expected it to pass, got %v", err)
	}
}
