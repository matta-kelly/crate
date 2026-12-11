package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/github"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/status"
	"github.com/matta-kelly/crate/internal/system"
)

// The npm ship (ship = "npm"): each version of a package goes to npm as the tarball its check packed, so what npm
// serves is what crate checked, and nothing on GitHub builds or checks it again. A check whose run makes a version of
// a package packs it, after scripts/check.sh passes, in the tools member that ran it: npm pkg set version=<version>,
// then npm pack, so the package's own prepack runs on the checked tree. The tarball is kept; a pack that fails refuses
// the change. The release that tags the version starts the attach, from a process of its own (crate npm <bare>): the
// kept tarball goes on the tag's GitHub release, made a draft and published once the file is on it, and the repo's
// workflow on `release: published` publishes that file to npm (npm publish <tarball>, by trusted publishing, with
// provenance). A version with no kept tarball (tagged before crate packed it, or a machine that lost it) gets no
// release: it is published by hand.
// Its state is in <bare>/crate/npm: released (each tag handled, one a line), kept/ (the checks' tarballs,
// <commit>-<tag>/<npm's file name>), run.log (the runs' output); npm.lock holds one run at a time.

// ShipNpm is crate.toml's ship for a repo whose versions go to npm.
const ShipNpm = "npm"

// keptPack is the folder of a check's tarball of the package version tag at commit.
func (r *Repo) keptPack(commit, tag string) string {
	return r.state("npm", "kept", commit+"-"+tag)
}

// packNpm packs, in the tools member of a passed check of the checkout dir, each package whose version the land would
// make, and keeps its tarball, unless this machine holds it already. Each pack is a step on the record. A pack that
// fails is the change's.
func (r *Repo) packNpm(ctx context.Context, s *system.System, dir string, decl declaration.Declaration, rec *record.Run, out io.Writer) error {
	tip, err := work(dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	for _, pkg := range decl.PackageList() {
		tag, _, err := r.nextVersion(tip, pkg, decl.PackageList())
		if err != nil || tag == "" {
			continue // no version: nothing ships; a package with no tag to count from is the release's to say
		}
		kept := r.keptPack(tip, tag)
		if _, err := os.Stat(kept); err == nil {
			continue
		}
		step := rec.Step(record.Pack)
		version := strings.TrimPrefix(tag, tagPrefix(pkg))
		fmt.Fprintf(out, "crate: packing %s %s\n", pkg, version)
		if err := r.pack(ctx, s, dir, pkg, version, kept, out); err != nil {
			step.End(err)
			fmt.Fprintf(out, "crate: the package %s did not pack: %v\n", pkg, err)
			return err
		}
		step.End(nil)
	}
	return nil
}

// pack runs npm pack of pkg in dir with version, in the tools member, into a folder of the checkout, and moves the
// tarball to kept through a folder beside it, so kept is whole or not there. The folder is made here, by the user the
// tools member's root maps to, so the move needs no other owner's leave.
func (r *Repo) pack(ctx context.Context, s *system.System, dir, pkg, version, kept string, out io.Writer) error {
	dest := filepath.Join(dir, ".crate-pack")
	_ = os.RemoveAll(dest)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(dest)
	script := "cd " + shellQuote(filepath.Join(dir, pkg)) + " && npm pkg set version=" + shellQuote(version) +
		" && npm pack --pack-destination " + shellQuote(dest)
	code, err := s.Run(ctx, []string{"sh", "-c", script}, nil, nil, out, out)
	if err != nil {
		return err
	}
	if code != 0 {
		return fault.Change(fmt.Errorf("npm pkg set version and npm pack exited %d", code))
	}
	tarballs, _ := filepath.Glob(filepath.Join(dest, "*.tgz"))
	if len(tarballs) != 1 {
		return fault.Change(fmt.Errorf("npm pack made %d tarballs, not one", len(tarballs)))
	}
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		return err
	}
	tmp := kept + ".new"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tarballs[0], filepath.Join(tmp, filepath.Base(tarballs[0]))); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	fmt.Fprintf(out, "crate: packed %s\n", filepath.Base(tarballs[0]))
	return os.Rename(tmp, kept)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// newestTag is the newest version tag of pkg on main, with its commit: "" for none.
func (r *Repo) newestTag(main, pkg string) (tag, commit string) {
	tag, err := r.git("describe", "--tags", "--abbrev=0", "--match", tagPrefix(pkg)+"[0-9]*", main)
	if err != nil {
		return "", ""
	}
	commit, err = r.git("rev-list", "-n", "1", tag)
	if err != nil {
		return "", ""
	}
	return tag, commit
}

type npmJob struct{ tag, commit string }

// npmWork is what the green main has to attach: each package's newest version that is not handled yet, for a repo with
// ship = "npm" and a copy on GitHub.
func (r *Repo) npmWork() []npmJob {
	main := r.greenMain()
	if main == "" || !r.hasGithub() {
		return nil
	}
	decl := r.declarationAt(main)
	if decl.Ship != ShipNpm {
		return nil
	}
	data, _ := os.ReadFile(r.state("npm", "released"))
	released := strings.Fields(string(data))
	var todo []npmJob
	for _, pkg := range decl.PackageList() {
		if tag, commit := r.newestTag(main, pkg); tag != "" && !slices.Contains(released, tag) {
			todo = append(todo, npmJob{tag, commit})
		}
	}
	return todo
}

// StartNpm starts crate npm <bare> when the green main has a version to attach and no run holds the lock. Its output
// goes to npm/run.log.
func (r *Repo) StartNpm() error {
	if len(r.npmWork()) == 0 {
		return nil
	}
	if err := os.MkdirAll(r.state("npm"), 0o755); err != nil {
		return err
	}
	unlock, free, err := r.tryLock("npm/npm.lock")
	if err != nil || !free {
		return err
	}
	unlock()
	return r.detach("npm/run.log", "npm", r.Bare)
}

// Npm attaches each version of the green main not handled yet to its GitHub release, until none is left, reading the
// green main again after each run. A failure ends the run, recorded; the next start tries again.
func (r *Repo) Npm(out io.Writer) error {
	if err := os.MkdirAll(r.state("npm"), 0o755); err != nil {
		return err
	}
	unlock, err := r.lock("npm/npm.lock")
	if err != nil {
		return err
	}
	defer unlock()
	for {
		todo := r.npmWork()
		if len(todo) == 0 {
			return nil
		}
		for _, job := range todo {
			if err := r.attach(job, out); err != nil {
				return err
			}
		}
	}
}

// errNotOnGitHub: the tag's copy to GitHub has not happened yet; the next green main copies it, and starts the attach.
var errNotOnGitHub = errors.New("the tag is not on GitHub yet")

// attach puts the kept tarball of job's version on the tag's GitHub release and publishes the release, which starts
// the repo's workflow that publishes it to npm. A version with no kept tarball is handled with nothing attached.
func (r *Repo) attach(job npmJob, out io.Writer) error {
	rec := r.begin(record.LayerRelease, "", job.commit, nil)
	step := rec.Step(record.Attach)
	fail := func(err error) error {
		step.End(err)
		rec.End(record.VerdictOf(err), record.Detail{Version: job.tag, FailedCheck: record.Attach, Reason: job.tag + ": " + err.Error() + "; the next start tries again"})
		fmt.Fprintf(out, "crate: %s: %v; the next start tries again\n", job.tag, err)
		return ErrRefused
	}
	kept := r.keptPack(job.commit, job.tag)
	tarballs, _ := filepath.Glob(filepath.Join(kept, "*.tgz"))
	if len(tarballs) != 1 {
		why := "no kept tarball (tagged before crate packed it, or this machine lost it): no release; publish it by hand"
		if err := r.appendState("npm", "released", job.tag); err != nil {
			return fail(err)
		}
		step.End(errors.New(why))
		rec.End(record.Error, record.Detail{Version: job.tag, FailedCheck: record.Attach, Reason: job.tag + " has " + why})
		fmt.Fprintf(out, "crate: %s has %s\n", job.tag, why)
		return nil
	}
	remote, err := r.git("ls-remote", "--tags", "--refs", "github", "refs/tags/"+job.tag)
	if err != nil {
		return fail(err)
	}
	if remote == "" {
		return fail(errNotOnGitHub)
	}
	url, err := r.git("remote", "get-url", "github")
	if err != nil {
		return fail(err)
	}
	repo, err := status.Repo(url)
	if err != nil {
		return fail(err)
	}
	data, err := os.ReadFile(tarballs[0])
	if err != nil {
		return fail(err)
	}
	name := filepath.Base(tarballs[0])
	page, err := github.Release(context.Background(), repo, job.tag, name, data)
	if err != nil {
		return fail(err)
	}
	if err := r.appendState("npm", "released", job.tag); err != nil {
		return fail(err)
	}
	step.End(nil)
	rec.End(record.Pass, record.Detail{Version: job.tag, Ref: page})
	fmt.Fprintf(out, "crate: %s is on the release of %s (%s); its workflow publishes it to npm\n", name, job.tag, page)
	// this version's tarballs: the one attached, and any of a run the queue split or refused
	stale, _ := filepath.Glob(filepath.Join(filepath.Dir(kept), "*-"+job.tag))
	for _, dir := range stale {
		// <commit>-<tag> alone: a folder package's tag (it-v1.0.0) ends as the root's of the same version does
		if commit := strings.TrimSuffix(filepath.Base(dir), "-"+job.tag); !strings.Contains(commit, "-") {
			_ = os.RemoveAll(dir)
		}
	}
	return nil
}
