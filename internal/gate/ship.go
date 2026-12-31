package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/declaration"
	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/record"
	"github.com/matta-kelly/crate/internal/ship"
	"github.com/matta-kelly/crate/internal/system"
)

// Ship: each [[apps]] with publish ships its image, the one a check built and ran, with its run files beside it, so a
// node runs what crate tested. It is the mechanism of the declared images (images.go), with the check's own build in
// place of a build of its own: a check that passes keeps each app it built by the hash of the app's inputs (keep); a
// new main publishes each app whose <publish>:<tag> is not published yet, the tag the build number of the last main
// that changed its inputs, from a process of its own (crate ship <bare>), so an upload never holds the queue. The same
// inputs keep their tag, so a change elsewhere in the repo publishes nothing. The rule is a node's: main is
// published. A publish that fails is tried again by the next start (the next main, the worker's start, crate
// apply), and a newer main takes the place of an older one not yet published.
// Its state is in <bare>/crate/ship: published (each <publish>:<tag> pushed, one a line), lost (each that has no image to
// push, one a line, once its error is on the record), run.log (the runs' output); ship.lock holds one run at a time.

// keptApp is the local image a check keeps of the app it built from inputs of hash.
func (r *Repo) keptApp(app, hash string) string { return r.keptApps() + app + ":" + hash }

// forChecks is that of an app that the run did not touch, and built since there was none. The checks to come play the app from
// it, and it is never published: only a change that touches an app is.
func forChecks(kept string) string { return kept + "-checks" }

// keptApps is what the name of each kept app's image starts with.
func (r *Repo) keptApps() string { return "localhost/crate-" + r.Name() + "-app-" }

// isKept says whether a kept image is there, and is of the history of a commit that dir knows. That of a run that did not
// become main as a whole is not: it may hold what was refused.
func isKept(ctx context.Context, kept, dir, commit string) (bool, error) {
	of, err := lookup(ctx, "image", "inspect", "--format", `{{index .Annotations "`+ship.RevisionKey+`"}}`, kept)
	if errors.Is(err, process.ErrNotKnown) {
		return false, err
	}
	if err != nil || !commitID.MatchString(of) {
		return false, nil
	}
	_, err = work(dir, "merge-base", "--is-ancestor", of, commit)
	return err == nil, nil
}

// shipped is one app of main to publish: its tag, and the hash its kept image is named by.
type shipped struct {
	app       declaration.App
	tag, hash string
}

// shipWork is what main has to publish: each app with publish whose <publish>:<tag> is not published yet and
// whose image a check kept. lost is each one whose image is not there (one that landed before it shipped, or an image that
// this machine lost) and that was not said yet: it has nothing to publish until a change to its inputs is kept.
func (r *Repo) shipWork(ctx context.Context) (main string, todo, lost []shipped, err error) {
	main = r.main()
	if main == "" {
		return "", nil, nil, nil
	}
	ctx = process.EnsureBudget(ctx, limit.Busy()) // all the apps' lookups wait within one budget
	decl := r.declarationAt(main)
	published, _ := r.publishedRefs(decl)
	said := r.stateLines("ship", "lost")
	for _, a := range decl.Apps {
		if a.Publish == "" {
			continue
		}
		tag, err := devimage.BuildNumber(r.Bare, main, a.Inputs())
		if err != nil {
			return main, nil, nil, err
		}
		if slices.Contains(published, a.Publish+":"+tag) {
			continue
		}
		hash, err := devimage.InputsHash(r.Bare, main, a.Inputs())
		if err != nil {
			return main, nil, nil, err
		}
		held, err := isKept(ctx, r.keptApp(a.Name, hash), r.Bare, main)
		if err != nil {
			return main, nil, nil, err
		}
		w := shipped{app: a, tag: tag, hash: hash}
		if held {
			todo = append(todo, w)
		} else if !slices.Contains(said, a.Publish+":"+tag) {
			lost = append(lost, w)
		}
	}
	return main, todo, lost, nil
}

var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// publishedRefs is each <publish>:<tag> the ship pushed, from ship/published. A file of one commit alone is the form
// before [[apps]]: the repo's one app published at that commit's build number, which decl, a crate.toml of [[apps]],
// names, so no tag is pushed again. old says the file is of that form and decl gives its place.
func (r *Repo) publishedRefs(decl declaration.Declaration) (refs []string, old bool) {
	refs = r.stateLines("ship", "published")
	if len(refs) != 1 || !commitID.MatchString(refs[0]) || len(decl.Apps) == 0 {
		return refs, false
	}
	var publishing []declaration.App
	for _, a := range decl.Apps {
		if a.Publish != "" {
			publishing = append(publishing, a)
		}
	}
	count, err := r.git("rev-list", "--count", "--first-parent", refs[0])
	if err != nil || len(publishing) != 1 {
		return nil, true
	}
	return []string{publishing[0].Publish + ":" + count}, true
}

// migratePublished writes ship/published of the form before [[apps]] as the refs it stands for.
func (r *Repo) migratePublished() error {
	refs, old := r.publishedRefs(r.declarationAt(r.main()))
	if !old {
		return nil
	}
	text := ""
	for _, ref := range refs {
		text += ref + "\n"
	}
	return os.WriteFile(r.state("ship", "published"), []byte(text), 0o644)
}

// StartShip starts crate ship <bare> when main has an app to publish, or one to say that it has no image of.
func (r *Repo) StartShip() error {
	_, todo, lost, err := r.shipWork(process.Once(context.Background()))
	return r.startJob("ship", len(todo)+len(lost) > 0, err)
}

// sayLost records that an app of main is not published, as this machine has no image of it that a check built: an error,
// once for each <publish>:<tag> (ship/lost), as no start publishes it.
func (r *Repo) sayLost(main string, w shipped, out io.Writer) error {
	ref := w.app.Publish + ":" + w.tag
	why := "no image that a check kept (it landed before it shipped, or this machine lost it): it is not published; the next change to its inputs publishes it"
	if err := r.appendState("ship", "lost", ref); err != nil {
		return err
	}
	r.begin(record.LayerRelease, "", main, nil).End(record.Error, record.Detail{App: w.app.Name, Version: w.tag,
		FailedCheck: record.Push, Reason: ref + " has " + why})
	fmt.Fprintf(out, "crate: %s has %s\n", ref, why)
	return nil
}

// Ship publishes main's apps until none is left, reading main again after each run, so a main
// that moved meanwhile is published too. An app whose publish fails holds up no other. It ends the run once each was
// tried, unless a newer main moved meanwhile; the next start tries it again. A main that moved as the run ended found the
// lock held and started nothing, so the run starts once more after it, when main is not the one that failed.
// The event published is said once all the apps of a new main are out, so an update bot never proposes a part of
// them. A run that fails says nothing: the start that publishes the rest says it.
func (r *Repo) Ship(out io.Writer) error {
	failed := ""    // the main whose publish failed
	unsaid := false // an app is published, and the event that says so waits for the others
	err := r.runJob("ship", func(ctx context.Context) (more bool, err error) {
		if err := r.migratePublished(); err != nil {
			return false, err
		}
		defer func() {
			if !more {
				r.dropKept(out)
			}
		}()
		main, todo, lost, err := r.shipWork(ctx)
		for _, w := range lost {
			err = errors.Join(err, r.sayLost(main, w, out))
		}
		if err != nil {
			failed = main
			fmt.Fprintf(out, "crate: the apps to publish: %v\n", err)
			return false, ErrRefused
		}
		unpublished := 0 // the apps of this main that did not go out
		for _, w := range todo {
			if r.publishApp(ctx, main, w, out) == nil {
				unsaid = true
			} else {
				unpublished++
			}
		}
		if unpublished > 0 {
			if r.main() == main {
				failed = main
				return false, ErrRefused
			}
			return true, nil // a newer main came: its apps are read again
		}
		if unsaid {
			r.event(EventPublished, main)
			unsaid = false
		}
		return len(todo) > 0, nil
	})
	if g := r.main(); err == nil || g != failed {
		if serr := r.StartShip(); serr != nil {
			fmt.Fprintf(out, "crate: the next publish did not start: %v\n", serr)
		}
	}
	return err
}

// publishApp pushes the app's kept image as <publish>:<tag>, then its run files, stamped with that tag, as
// <publish>-quadlets:<tag>, and prints and records the pin line a node's releases file takes. The run files are
// main's; their revision and time are the commit the kept image was built from, as the image's own are.
func (r *Repo) publishApp(ctx context.Context, main string, w shipped, out io.Writer) error {
	a := w.app
	image := a.Publish + ":" + w.tag
	rec := r.begin(record.LayerRelease, "", main, nil)
	authfile := ship.AuthFile()
	fail := func(step *record.Step, err error) error {
		step.End(err)
		rec.End(record.VerdictOf(err), record.Detail{App: a.Name, Version: w.tag, Reason: err.Error()})
		fmt.Fprintf(out, "crate: %s is not published: %v; the next start tries again\n", image, err)
		return err
	}

	step := rec.Step(record.Push)
	if err := ship.Login(authfile); err != nil {
		return fail(step, err)
	}
	kept := r.keptApp(a.Name, w.hash)
	commit, err := lookup(ctx, "image", "inspect", "--format", `{{index .Annotations "`+ship.RevisionKey+`"}}`, kept)
	if err != nil {
		return fail(step, err)
	}
	if !commitID.MatchString(commit) {
		return fail(step, fmt.Errorf("the kept image %s names no commit it was built from", kept))
	}
	args := []string{"push", "--authfile", authfile, "--quiet"}
	if ship.Plain(a.Publish) {
		args = append(args, "--tls-verify=false")
	}
	if _, err := podman(limit.Push(), append(args, kept, image)...); err != nil {
		return fail(step, fmt.Errorf("the image's push to %s: %w", image, err))
	}
	step.End(nil)

	step = rec.Step(record.RunFiles)
	// the definition and production's values, and the app's own .kube if it has one: a workspace's dev.yaml stays in
	// the repo
	files, err := r.runFiles(main, a.Folder, []string{system.DefinitionFile, system.ProdValuesFile}, []string{a.Name + ".kube"})
	if err != nil {
		return fail(step, err)
	}
	if files, err = ship.Definition(a.Name, files); err != nil {
		return fail(step, err)
	}
	if files, err = ship.Stamp(files, w.tag); err != nil {
		return fail(step, err)
	}
	source, when, err := r.origin(commit)
	if err != nil {
		return fail(step, err)
	}
	target := ship.Quadlets(a.Publish)
	ctx, cancel := context.WithTimeout(context.Background(), limit.Push())
	defer cancel()
	pushed, err := ship.PushArtifact(ctx, files, target, source, commit, when, w.tag, authfile)
	if err != nil {
		return fail(step, fmt.Errorf("the run files' push to %s:%s: %w", target.Repository, w.tag, err))
	}
	step.End(nil)

	pin := ship.Pin(a.Name, w.tag, target.Repository, pushed.Digest)
	if err := r.appendState("ship", "published", image); err != nil {
		return fail(step, err)
	}
	rec.End(record.Pass, record.Detail{App: a.Name, Version: w.tag, Ref: target.Repository + "@" + pushed.Digest})
	fmt.Fprintf(out, "crate: published %s from %s; the pin line:\n%s\n", image, short(commit), pin)
	return nil
}

// runFiles is the files of folder at commit, read from the bare repo: every file, or with only those it names, each
// of which must be there, and those may names that are there. The folder holds only files.
func (r *Repo) runFiles(commit, folder string, only, may []string) ([]ship.File, error) {
	folder = path.Clean(folder)
	list, err := r.git("ls-tree", commit+":"+folder)
	if err != nil {
		return nil, fmt.Errorf("the run files: %s is not a folder at %s", folder, short(commit))
	}
	var files []ship.File
	for _, line := range lines(list) {
		meta, name, _ := strings.Cut(line, "\t")
		if only != nil && !slices.Contains(only, name) && !slices.Contains(may, name) {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("the run files: %s/%s is not a file; the folder holds only files", folder, name)
		}
		var blob bytes.Buffer
		err := process.Run(context.Background(), process.Call{Prog: "git", Args: []string{"-C", r.Bare, "cat-file", "blob", fields[2]},
			Env: r.bareEnv, Limit: limit.Git(), Stdout: &blob})
		data := blob.Bytes()
		if err != nil {
			return nil, fmt.Errorf("the run files: %s/%s: %w", folder, name, err)
		}
		files = append(files, ship.File{Name: name, Data: data})
	}
	for _, name := range only {
		if !slices.ContainsFunc(files, func(f ship.File) bool { return f.Name == name }) {
			return nil, fmt.Errorf("the run files: %s/%s is not there at %s", folder, name, short(commit))
		}
	}
	return files, nil
}

// DropKept removes each kept image that no check and no publish needs. It keeps that of main's inputs, from which
// the checks play an app that no change touches, and those of a commit after main, which wait for their own turn
// (a run that passed behind the head); the commit is the one the image names as its revision. So
// a build a newer one superseded goes, and that of a run that never landed. A repo with no app has none, and is not asked.
//
// It is clean-up, so it asks the store once (process.Once). A store that is busy has not said what an image is, and an
// image it has not said anything of stays: never removed on a "not known yet", for the next run to ask again.
func (r *Repo) DropKept(out io.Writer) {
	unlock, free, err := r.tryLock("ship/ship.lock")
	if err != nil || !free { // a publish drops them itself
		return
	}
	defer unlock()
	r.dropKept(out)
}

func (r *Repo) dropKept(out io.Writer) {
	ctx := process.Once(context.Background())
	main, now := r.main(), []string{}
	if main == "" {
		return
	}
	for _, a := range r.declarationAt(main).Apps {
		hash, err := devimage.InputsHash(r.Bare, main, a.Inputs())
		if err != nil {
			fmt.Fprintf(out, "crate: the kept images: %v\n", err)
			return
		}
		now = append(now, r.keptApp(a.Name, hash), forChecks(r.keptApp(a.Name, hash)))
	}
	if len(now) == 0 {
		return
	}
	refs, err := lookup(ctx, "images", "--filter", "reference="+r.keptApps()+"*", "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		fmt.Fprintf(out, "crate: the kept images: %v\n", err)
		return
	}
	for _, ref := range strings.Fields(refs) {
		// podman lists every name of an image that has one such name, and the others are not crate's
		if slices.Contains(now, ref) || !strings.HasPrefix(ref, r.keptApps()) {
			continue
		}
		commit, err := lookup(ctx, "image", "inspect", "--format", `{{index .Annotations "`+ship.RevisionKey+`"}}`, ref)
		if errors.Is(err, process.ErrNotKnown) {
			continue // the store has not said what it is: it stays, and the next run asks again
		}
		if err == nil && commitID.MatchString(commit) && commit != main {
			if _, err := r.git("merge-base", "--is-ancestor", main, commit); err == nil {
				continue // after main: its turn comes
			}
		}
		if _, err := lookup(ctx, "image", "rm", ref); err != nil && !errors.Is(err, process.ErrNotKnown) {
			fmt.Fprintf(out, "crate: the kept image %s is still there: %v\n", ref, err)
		}
	}
}

// busyBudget gives ctx the one budget of waiting for a busy store that a check has, unless it has one (process.EnsureBudget).
// The queue's check (checkRun) takes it at its top, so its run and the builds after it share it.
func busyBudget(ctx context.Context) context.Context { return process.EnsureBudget(ctx, limit.Busy()) }

// lookup is a podman call that only reads this machine's store or moves a name in it (inspect, images, image rm). A
// store that is busy is waited for within the caller's budget (process.Await, process.EnsureBudget).
func lookup(ctx context.Context, args ...string) (string, error) {
	return process.Await(ctx, process.Call{Prog: "podman", Args: args, Limit: limit.Podman()})
}

// podman runs podman with args within d. Its stdout, trimmed; on a failure, its stderr in the error.
func podman(d time.Duration, args ...string) (string, error) {
	return process.Output(context.Background(), process.Call{Prog: "podman", Args: args, Limit: d})
}
