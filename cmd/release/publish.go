package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/matta-kelly/crate/internal/gate"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/record"
)

// publish: from a clean main equal to GitHub's, run crate's check, tag v<version>, move the major tag to it,
// put the asset on the releases of both, push the same files as the OCI artifact a server pins, and say published. A run that failed goes on from the step that failed: a tag at this
// commit is kept (its check passed), and a release already made gets its asset replaced.
// A dry run builds the asset and does nothing else.
func publish(v version, dryRun bool) error {
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if err := os.Chdir(root); err != nil {
		return err
	}
	commit, err := git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if dryRun {
		files, err := assetFiles(root, v, commit)
		if err != nil {
			return err
		}
		path, err := buildAsset(root, files)
		if err == nil {
			fmt.Println(path)
		}
		return err
	}
	if err := requireCleanMain(); err != nil {
		return err
	}
	if err := requirePublic(); err != nil {
		return err
	}
	tagged, err := tagAt(v.tag)
	if err != nil {
		return err
	}
	switch {
	case tagged == commit: // a run that failed after its check kept the tag
	case tagged != "":
		return fmt.Errorf("%s exists at %s, not at this commit", v.tag, tagged)
	default:
		if err := process.Run(context.Background(), process.Call{Prog: "just", Args: []string{"check"}, Limit: limit.Check(),
			Stdout: os.Stderr, Stderr: os.Stderr}); err != nil {
			return err
		}
		if _, err := git("tag", v.tag); err != nil {
			return err
		}
	}
	if _, err := git("tag", "-f", v.major, v.tag); err != nil {
		return err
	}
	if _, err := git("push", "-q", "origin", v.tag); err != nil {
		return err
	}
	if _, err := git("push", "-q", "-f", "origin", v.major); err != nil {
		return err
	}
	files, err := assetFiles(root, v, commit)
	if err != nil {
		return err
	}
	path, err := buildAsset(root, files)
	if err != nil {
		return err
	}
	if err := putAsset(v.tag, path, "crate "+v.number); err != nil {
		return err
	}
	if err := putAsset(v.major, path, "crate "+v.major+": the latest "+v.major+" version"); err != nil {
		return err
	}
	pin, digest, err := pushArtifact(v, commit, files)
	if err != nil {
		return err
	}
	if pin == "" {
		fmt.Printf("release: %s, and %s points at it (no artifact: CRATE_RELEASE_ARTIFACT=off)\n", v.tag, v.major)
		return nil
	}
	recordPublished(v, commit, digest)
	// the server's update bot watches this event, so it proposes the pin at once, not at its next pass
	gate.Event("crate", gate.EventPublished, commit)
	fmt.Printf("release: %s, and %s points at it; a node pins it as:\n%s\n", v.tag, v.major, pin)
	return nil
}

func requireCleanMain() error {
	branch, err := git("symbolic-ref", "--short", "HEAD")
	if err != nil {
		return err
	}
	if branch != "main" {
		return fmt.Errorf("not on main")
	}
	dirty, err := git("status", "--porcelain")
	if err != nil {
		return err
	}
	if dirty != "" {
		return fmt.Errorf("the checkout has uncommitted changes")
	}
	if _, err := git("fetch", "-q", "--force", "origin", "main", "--tags"); err != nil {
		return err
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	github, err := git("rev-parse", "origin/main")
	if err != nil {
		return err
	}
	if head != github {
		return fmt.Errorf("main is not GitHub's main")
	}
	return nil
}

// requirePublic: the asset is read with no token, so the repo must be public.
func requirePublic() error {
	visibility, err := gh("repo", "view", repo, "--json", "visibility", "--jq", ".visibility")
	if err != nil {
		return err
	}
	if strings.TrimSpace(visibility) != "PUBLIC" {
		return fmt.Errorf("%s is %s: the asset needs no token only when the repo is PUBLIC", repo, visibility)
	}
	return nil
}

// tagAt is the commit a tag names, or "" when there is no such tag.
func tagAt(tag string) (string, error) {
	if _, err := git("rev-parse", "-q", "--verify", "refs/tags/"+tag); err != nil {
		return "", nil
	}
	return git("rev-parse", "refs/tags/"+tag+"^{commit}")
}

// recordPublished puts crate's own published line on the record, as the lines of the apps and artifacts it publishes
// are: layer release, app crate, the version as a pin names it, the artifact with its digest, and the commit. It is
// the first hop of crate's own chain. The line goes to this account's record and to the journal, which the node's
// shipper reads; CRATE_JOURNAL=off keeps it out of the journal, as it does for a test.
func recordPublished(v version, commit, digest string) {
	record.Journal = os.Getenv(record.JournalEnv) != "off"
	run := record.Start(record.Person(), nil, record.Line{Layer: record.LayerRelease, Repo: "crate", Commit: commit})
	run.End(record.Pass, record.Detail{App: "crate", Version: v.tag, Ref: Artifact + "@" + digest})
}
