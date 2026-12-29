package gate

import (
	"context"
	"fmt"
	"io"
	"path"
	"slices"

	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/ship"
)

// Images: the images a repo declares in crate.toml ([[images]]), each built from its own inputs in a rootless build of
// the commit's tree (devimage.BuildAt). A check whose changes touch an image's inputs builds it, and keeps it on this
// machine by its inputs' hash, so the image a node runs is the one the gate built; a build that fails refuses the
// change. A green main publishes each image whose tag, the build number of the last main that changed its inputs, is
// not published yet, from a process of its own (crate images <bare>): the kept build, else one from that main. The
// same inputs keep their tag, so a change elsewhere in the repo publishes nothing, and no pin bump makes a new image.
// Its state is in <bare>/crate/images: published (each <publish>:<tag> pushed, one a line), run.log (the runs'
// output); images.lock holds one run at a time.

// keptImage is this machine's build of an image from inputs of hash.
func (r *Repo) keptImage(img declaration.Image, hash string) string {
	return "localhost/crate-" + r.Name() + "-image-" + path.Base(img.Publish) + ":" + hash
}

// buildImages builds, in a check of a run on base, each image whose inputs the run's changes touch, from the run's
// tree in dir, unless this machine holds that build already. Each build is a step on the record.
func (r *Repo) buildImages(ctx context.Context, dir, base string, decl declaration.Declaration, rec *record.Run, out io.Writer) error {
	ctx = process.EnsureBudget(ctx, limit.Busy()) // the lookups of all the images wait within one budget
	for _, img := range decl.Images {
		changed, err := devimage.Changed(dir, base, "HEAD", img.Inputs)
		if err != nil {
			return err
		}
		if !changed {
			continue
		}
		hash, err := devimage.InputsHash(dir, "HEAD", img.Inputs)
		if err != nil {
			return err
		}
		kept := r.keptImage(img, hash)
		held, err := isKept(ctx, kept, dir, "HEAD")
		if err != nil {
			return err
		}
		if held {
			continue
		}
		step := rec.Step(record.Image)
		fmt.Fprintf(out, "crate: building %s from its inputs (%s)\n", img.Publish, hash)
		err = r.buildImage(ctx, dir, "HEAD", img, kept, out)
		if step.End(err); err != nil {
			return err
		}
	}
	return nil
}

// buildImage builds img from a commit that dir knows, and tests it. Only then has it its kept name, and the commit is on it:
// it may hold a file that its inputs do not name, so it counts only where that commit is (isKept).
func (r *Repo) buildImage(ctx context.Context, dir, rev string, img declaration.Image, kept string, out io.Writer) error {
	commit, err := work(dir, "rev-parse", rev)
	if err != nil {
		return err
	}
	source, when, err := r.origin(commit)
	if err != nil {
		return err
	}
	made := kept + "-" + commit // two runs may build it at once
	defer devimage.RemoveImage(made)
	if err := devimage.BuildAt(ctx, dir, commit, img.Containerfile, made, "", out); err != nil {
		fmt.Fprintf(out, "crate: the image %s did not build: %v\n", img.Publish, err)
		return err
	}
	if img.Test != "" {
		if err := devimage.TestIn(ctx, dir, commit, made, img.Test, "", out); err != nil {
			fmt.Fprintf(out, "crate: the image %s failed its test: %v\n", img.Publish, err)
			return err
		}
	}
	return devimage.Stamp(ctx, made, kept, ship.ImageFlags(ship.Annotations(source, commit, when), ""), out)
}

// imagesWork is what the green main has to publish: each declared image whose <publish>:<tag> is not published yet.
func (r *Repo) imagesWork() (main string, todo []declaration.Image, tags []string, err error) {
	main = r.greenMain()
	if main == "" {
		return "", nil, nil, nil
	}
	decl := r.declarationAt(main)
	published := r.stateLines("images", "published")
	for _, img := range decl.Images {
		tag, err := devimage.BuildNumber(r.Bare, main, img.Inputs)
		if err != nil {
			return main, nil, nil, err
		}
		if !slices.Contains(published, img.Publish+":"+tag) {
			todo, tags = append(todo, img), append(tags, tag)
		}
	}
	return main, todo, tags, nil
}

// StartImages starts crate images <bare> when the green main has an image to publish.
func (r *Repo) StartImages() error {
	_, todo, _, err := r.imagesWork()
	return r.startJob("images", len(todo) > 0, err)
}

// Images publishes the green main's images until none is left.
func (r *Repo) Images(out io.Writer) error {
	return r.runJob("images", func(context.Context) (bool, error) {
		main, todo, tags, err := r.imagesWork()
		if err != nil {
			fmt.Fprintf(out, "crate: the images to publish: %v\n", err)
			return false, ErrRefused
		}
		for i, img := range todo {
			if err := r.publishDeclared(main, img, tags[i], out); err != nil {
				return false, err
			}
		}
		if len(todo) > 0 { // once, after the last, as for the apps (ship.go)
			r.event(EventPublished, main)
		}
		return len(todo) > 0, nil
	})
}

// publishDeclared pushes main's build of img as <publish>:<tag>, and moves its point tag to it.
func (r *Repo) publishDeclared(main string, img declaration.Image, tag string, out io.Writer) error {
	rec := r.begin(record.LayerImage, "", main, nil)
	ref := img.Publish + ":" + tag
	detail := record.Detail{App: path.Base(img.Publish), Version: tag, Ref: ref} // as an artifact's line has them
	fail := func(step *record.Step, err error) error {
		step.End(err)
		d := detail
		d.Reason = err.Error()
		rec.End(record.VerdictOf(err), d)
		fmt.Fprintf(out, "crate: %s: %v; the next start tries again\n", ref, err)
		return ErrRefused
	}
	step := rec.Step(record.Image)
	hash, err := devimage.InputsHash(r.Bare, main, img.Inputs)
	if err != nil {
		return fail(step, err)
	}
	kept := r.keptImage(img, hash)
	held, err := isKept(process.EnsureBudget(context.Background(), limit.Busy()), kept, r.Bare, main)
	if err == nil && !held { // a main that landed before its image was declared, or a build this machine no longer holds
		err = r.buildImage(context.Background(), r.Bare, main, img, kept, out)
	}
	if err != nil {
		return fail(step, err)
	}
	step.End(nil)
	step = rec.Step(record.Push)
	authfile := ship.AuthFile()
	if err := ship.Login(authfile); err != nil {
		return fail(step, err)
	}
	// the image carries the commit it is published from and its tag, as the apps' images carry theirs (ship.ImageFlags)
	source, when, err := r.origin(main)
	if err != nil {
		return fail(step, err)
	}
	stamped := kept + "-stamped"
	defer devimage.RemoveImage(stamped)
	if err := devimage.Stamp(context.Background(), kept, stamped, ship.ImageFlags(ship.Annotations(source, main, when), tag), out); err != nil {
		return fail(step, err)
	}
	if err := devimage.Push(stamped, ref, authfile, out); err != nil {
		return fail(step, err)
	}
	if img.Point != "" {
		if err := devimage.Push(stamped, img.Publish+":"+img.Point, authfile, out); err != nil {
			return fail(step, err)
		}
	}
	if err := r.appendState("images", "published", ref); err != nil {
		return fail(step, err)
	}
	step.End(nil)
	rec.End(record.Pass, detail)
	fmt.Fprintf(out, "crate: published %s\n", ref)
	return nil
}
