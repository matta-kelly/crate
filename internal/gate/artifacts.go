package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/ship"
)

// Artifacts: the programs a repo declares in crate.toml ([[artifacts]]), each the files of the last stage of its
// Containerfile, built from the commit's tree with the version as VERSION (devimage.ExportAt) and published as an OCI
// artifact, <publish>:<version>, one deterministic tar.gz layer, for a node to pin. A check whose run makes a version of
// the artifact's package builds it with that version and keeps it, so the files a node runs are the ones the gate
// built; a build that fails refuses the change. The release that tags the version starts its publish, from a process
// of its own (crate artifacts <bare>): the kept build, else one from the tag.
// Its state is in <bare>/crate/artifacts: published (each <publish>:<version> pushed, one a line), kept/ (the checks'
// builds, <name>/<commit>-<version>), run.log (the runs' output); artifacts.lock holds one run at a time.

// keptArtifact is the folder of a check's build of a at commit with version.
func (r *Repo) keptArtifact(a declaration.Artifact, commit, version string) string {
	return r.state("artifacts", "kept", path.Base(a.Publish), commit+"-"+version)
}

// buildArtifacts builds, in a check of a run whose tip is tip, each artifact whose package the land would make a
// version of, from the run's tree in dir, and keeps it, unless this machine holds that build already. Each build is a
// step on the record.
func (r *Repo) buildArtifacts(ctx context.Context, dir, tip string, decl declaration.Declaration, rec *record.Run, out io.Writer) error {
	for _, a := range decl.Artifacts {
		version, _, err := r.nextVersion(tip, a.Pkg(), decl.PackageList())
		if err != nil || version == "" {
			continue // no version: nothing ships; a package with no tag to count from is the release's to say
		}
		version = strings.TrimPrefix(version, tagPrefix(a.Pkg()))
		kept := r.keptArtifact(a, tip, version)
		if _, err := os.Stat(kept); err == nil {
			continue
		}
		step := rec.Step(record.Artifact)
		fmt.Fprintf(out, "crate: building %s %s\n", a.Publish, version)
		if err := r.exportArtifact(ctx, dir, "HEAD", a, version, kept, out); err != nil {
			step.End(err, a.Publish)
			fmt.Fprintf(out, "crate: the artifact %s did not build: %v\n", a.Publish, err)
			return err
		}
		step.End(nil, a.Publish+" "+version)
	}
	return nil
}

// exportArtifact builds a at rev of root with version into kept, through a folder beside it, so kept is whole or not
// there.
func (r *Repo) exportArtifact(ctx context.Context, root, rev string, a declaration.Artifact, version, kept string, out io.Writer) error {
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		return err
	}
	tmp := kept + ".new"
	_ = os.RemoveAll(tmp)
	if err := devimage.ExportAt(ctx, root, rev, a.Containerfile, version, tmp, out); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if _, err := artifactFiles(tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return os.Rename(tmp, kept)
}

// artifactFiles reads the folder of a build: each regular file, by its path in the folder. A build that holds no file,
// or a link or device, is an error: the artifact is files alone.
func artifactFiles(dir string) ([]ship.File, error) {
	var files []ship.File
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name, _ := filepath.Rel(dir, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("the artifact holds %s, which is not a file", name)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files = append(files, ship.File{Name: filepath.ToSlash(name), Data: data, Exec: info.Mode()&0o111 != 0})
		return nil
	})
	if err == nil && len(files) == 0 {
		err = errors.New("the artifact holds no file: its last stage is empty")
	}
	return files, err
}

// artifactVersion is a package's newest version tag on main, with its commit and its version: "" for none.
func (r *Repo) artifactVersion(main string, a declaration.Artifact) (tag, commit, version string) {
	tag, err := r.git("describe", "--tags", "--abbrev=0", "--match", tagPrefix(a.Pkg())+"[0-9]*", main)
	if err != nil {
		return "", "", ""
	}
	commit, err = r.git("rev-list", "-n", "1", tag)
	if err != nil {
		return "", "", ""
	}
	return tag, commit, strings.TrimPrefix(tag, tagPrefix(a.Pkg()))
}

type artifactJob struct {
	a                    declaration.Artifact
	tag, commit, version string
}

// artifactsWork is what the green main has to publish: each declared artifact whose package's newest version is not
// published yet.
func (r *Repo) artifactsWork() []artifactJob {
	main := r.greenMain()
	if main == "" {
		return nil
	}
	data, _ := os.ReadFile(r.state("artifacts", "published"))
	published := strings.Fields(string(data))
	var todo []artifactJob
	for _, a := range r.declarationAt(main).Artifacts {
		tag, commit, version := r.artifactVersion(main, a)
		if version != "" && !slices.Contains(published, a.Publish+":"+version) {
			todo = append(todo, artifactJob{a, tag, commit, version})
		}
	}
	return todo
}

// StartArtifacts starts crate artifacts <bare> when the green main has an artifact to publish and no run holds the
// lock. Its output goes to artifacts/run.log.
func (r *Repo) StartArtifacts() error {
	if len(r.artifactsWork()) == 0 {
		return nil
	}
	if err := os.MkdirAll(r.state("artifacts"), 0o755); err != nil {
		return err
	}
	unlock, free, err := r.tryLock("artifacts/artifacts.lock")
	if err != nil || !free {
		return err
	}
	unlock()
	return r.detach("artifacts/run.log", "artifacts", r.Bare)
}

// Artifacts publishes the green main's artifacts until none is left, reading the green main again after each run. A
// failure ends the run, recorded; the next start tries again.
func (r *Repo) Artifacts(out io.Writer) error {
	if err := os.MkdirAll(r.state("artifacts"), 0o755); err != nil {
		return err
	}
	unlock, err := r.lock("artifacts/artifacts.lock")
	if err != nil {
		return err
	}
	defer unlock()
	for {
		todo := r.artifactsWork()
		if len(todo) == 0 {
			return nil
		}
		for _, job := range todo {
			if err := r.publishArtifact(job, out); err != nil {
				return err
			}
		}
	}
}

// publishArtifact pushes the build of job's version as <publish>:<version>, and prints and records the pin line a
// node takes: <name> <version> <publish> <manifest digest>.
func (r *Repo) publishArtifact(job artifactJob, out io.Writer) error {
	ref := job.a.Publish + ":" + job.version
	rec := r.begin("artifact", "", job.commit, nil)
	fail := func(step *record.Step, err error) error {
		step.End(err, "")
		rec.End(record.Fail, err.Error())
		fmt.Fprintf(out, "crate: %s: %v; the next start tries again\n", ref, err)
		return ErrRefused
	}
	step := rec.Step(record.Artifact)
	kept := r.keptArtifact(job.a, job.commit, job.version)
	if _, err := os.Stat(kept); err == nil {
		step.End(nil, "kept")
	} else {
		// a version tagged before its artifact was declared, or a build this machine no longer holds
		if err := r.exportArtifact(context.Background(), r.Bare, job.tag, job.a, job.version, kept, out); err != nil {
			return fail(step, err)
		}
		step.End(nil, "built")
	}
	step = rec.Step(record.Push)
	files, err := artifactFiles(kept)
	if err != nil {
		return fail(step, err)
	}
	authfile := ship.AuthFile()
	if err := ship.Login(authfile); err != nil {
		return fail(step, err)
	}
	when, err := r.git("show", "-s", "--format=%cI", job.commit)
	if err != nil {
		return fail(step, err)
	}
	created, err := time.Parse(time.RFC3339, when)
	if err != nil {
		return fail(step, err)
	}
	source := ""
	if url, err := r.git("remote", "get-url", "github"); err == nil {
		source = ship.Source(url)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit.Push())
	defer cancel()
	pushed, err := ship.PushArtifact(ctx, files, ship.Program(job.a.Publish), source, job.commit, created, job.version,
		authfile)
	if err != nil {
		return fail(step, fmt.Errorf("the push: %w", err))
	}
	if err := r.appendState("artifacts", "published", ref); err != nil {
		return fail(step, err)
	}
	step.End(nil, ref+"@"+pushed.Digest)
	pin := ship.Pin(path.Base(job.a.Publish), job.version, job.a.Publish, pushed.Digest)
	rec.End(record.Pass, pin)
	r.event(EventPublished, job.commit)
	fmt.Fprintf(out, "crate: published %s; a node pins it as:\n%s\n", ref, pin)
	// this version's builds: the one published, and any of a run the queue split or refused
	stale, _ := filepath.Glob(filepath.Join(filepath.Dir(kept), "*-"+job.version))
	for _, dir := range stale {
		_ = os.RemoveAll(dir)
	}
	return nil
}
