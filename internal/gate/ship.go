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
// green main publishes each app whose <publish>:<tag> is not published yet, the tag the build number of the last main
// that changed its inputs, from a process of its own (crate ship <bare>), so an upload never holds the queue. The same
// inputs keep their tag, so a change elsewhere in the repo publishes nothing. The rule is a node's: the green main is
// published. A publish that fails is tried again by the next start (the next green main, the worker's start, crate
// apply), and a newer green main takes the place of an older one not yet published.
// Its state is in <bare>/crate/ship: published (each <publish>:<tag> pushed, one a line), run.log (the runs' output);
// ship.lock holds one run at a time.

// keptApp is the local image a check keeps of the app it built from inputs of hash.
func (r *Repo) keptApp(app, hash string) string { return r.keptApps() + app + ":" + hash }

// keptApps is what the name of each kept app's image starts with.
func (r *Repo) keptApps() string { return "localhost/crate-" + r.Name() + "-app-" }

// greenMain is the main to publish: main, for a repo with no postsubmit, else the last main postsubmit passed. ""
// for none.
func (r *Repo) greenMain() string {
	main := r.main()
	if main == "" || r.PostsubmitOf(main) == "" {
		return main
	}
	data, _ := os.ReadFile(r.state("postsubmit", "green"))
	return strings.TrimSpace(string(data))
}

// shipped is one app of the green main to publish: its tag, and the hash its kept image is named by.
type shipped struct {
	app       declaration.App
	tag, hash string
}

// shipWork is what the green main has to publish: each app with publish whose <publish>:<tag> is not published yet and
// whose image a check kept. An app with no kept image (one that landed before it shipped) has nothing to publish: the
// next change to its inputs is kept.
func (r *Repo) shipWork(ctx context.Context) (main string, todo []shipped, err error) {
	main = r.greenMain()
	if main == "" {
		return "", nil, nil
	}
	ctx = process.EnsureBudget(ctx, limit.Busy()) // all the apps' lookups wait within one budget
	decl := r.declarationAt(main)
	published, _ := r.publishedRefs(decl)
	for _, a := range decl.Apps {
		if a.Publish == "" {
			continue
		}
		tag, err := devimage.BuildNumber(r.Bare, main, a.Inputs())
		if err != nil {
			return main, nil, err
		}
		if slices.Contains(published, a.Publish+":"+tag) {
			continue
		}
		hash, err := devimage.InputsHash(r.Bare, main, a.Inputs())
		if err != nil {
			return main, nil, err
		}
		held, err := devimage.InStore(ctx, r.keptApp(a.Name, hash))
		if err != nil {
			return main, nil, err
		}
		if held {
			todo = append(todo, shipped{app: a, tag: tag, hash: hash})
		}
	}
	return main, todo, nil
}

var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// publishedRefs is each <publish>:<tag> the ship pushed, from ship/published. A file of one commit alone is the form
// before [[apps]]: the repo's one app published at that commit's build number, which decl, a crate.toml of [[apps]],
// names, so no tag is pushed again. old says the file is of that form and decl gives its place.
func (r *Repo) publishedRefs(decl declaration.Declaration) (refs []string, old bool) {
	data, _ := os.ReadFile(r.state("ship", "published"))
	refs = strings.Fields(string(data))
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
	refs, old := r.publishedRefs(r.declarationAt(r.greenMain()))
	if !old {
		return nil
	}
	text := ""
	for _, ref := range refs {
		text += ref + "\n"
	}
	return os.WriteFile(r.state("ship", "published"), []byte(text), 0o644)
}

// StartShip starts crate ship <bare> when the green main has an app to publish and no publish runs. Its output goes to
// ship/run.log.
func (r *Repo) StartShip() error {
	_, todo, err := r.shipWork(process.Once(context.Background()))
	if errors.Is(err, process.ErrNotKnown) {
		return nil // the store is busy: the next start asks again
	}
	if err != nil || len(todo) == 0 {
		return err
	}
	if err := os.MkdirAll(r.state("ship"), 0o755); err != nil {
		return err
	}
	unlock, free, err := r.tryLock("ship/ship.lock")
	if err != nil || !free {
		return err
	}
	unlock()
	return r.detach("ship/run.log", "ship", r.Bare)
}

// Ship publishes the green main's apps until none is left, reading the green main again after each run, so a main
// that went green meanwhile is published too. A failed publish ends the run unless a newer main went green meanwhile;
// the next start tries it again. A main that went green as the run ended found the lock held and started nothing, so
// the run starts once more after it, when the green main is not the one that failed.
func (r *Repo) Ship(out io.Writer) error {
	failed, err := r.shipAll(out)
	if g := r.greenMain(); err == nil || g != failed {
		if serr := r.StartShip(); serr != nil {
			fmt.Fprintf(out, "crate: the next publish did not start: %v\n", serr)
		}
	}
	return err
}

// shipAll is Ship's run under the lock. It gives the green main whose publish failed, with the error.
func (r *Repo) shipAll(out io.Writer) (string, error) {
	if err := os.MkdirAll(r.state("ship"), 0o755); err != nil {
		return "", err
	}
	unlock, err := r.lock("ship/ship.lock")
	if err != nil {
		return "", err
	}
	defer unlock()
	if err := r.migratePublished(); err != nil {
		return "", err
	}
	// every lookup of this run waits for a busy store within one budget
	ctx := process.EnsureBudget(context.Background(), limit.Busy())
	defer r.dropKept(out)
	for {
		main, todo, err := r.shipWork(ctx)
		if err != nil {
			fmt.Fprintf(out, "crate: the apps to publish: %v\n", err)
			return main, ErrRefused
		}
		if len(todo) == 0 {
			return "", nil
		}
		for _, w := range todo {
			if err := r.publishApp(ctx, main, w, out); err != nil {
				if r.greenMain() == main {
					return main, ErrRefused
				}
				break // a newer main went green: its apps are read again
			}
		}
	}
}

// publishApp pushes the app's kept image as <publish>:<tag>, then its run files, stamped with that tag, as
// <publish>-quadlets:<tag>, and prints and records the pin line a node's releases file takes. The run files are the
// green main's; their revision and time are the commit the kept image was built from, as the image's own are.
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
	created, err := r.git("log", "-1", "--format=%cI", commit)
	if err != nil {
		return fail(step, err)
	}
	when, err := time.Parse(time.RFC3339, created)
	if err != nil {
		return fail(step, err)
	}
	source := ""
	if url, err := r.git("remote", "get-url", "github"); err == nil {
		source = ship.Source(url)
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
	r.eventLine(EventPublished, fmt.Sprintf("%s %s %s %s", r.Name(), a.Name, w.tag, commit))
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

// dropKept removes each kept image a publish no longer needs. It keeps the green main's builds not yet published, and
// those of a commit after the green main, which wait for their own turn (a newer main in postsubmit, a run that
// passed behind the head); the commit is the one the image names as its revision. So what was published goes, and so
// does what never will be: a build a newer one superseded, a run that never landed.
//
// It is clean-up, so it asks the store once (process.Once). A store that is busy has not said what an image is, and an
// image it has not said anything of stays: never removed on a "not known yet", for the next run to ask again.
func (r *Repo) dropKept(out io.Writer) {
	ctx := process.Once(context.Background())
	refs, err := lookup(ctx, "images", "--filter", "reference="+r.keptApps()+"*", "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		fmt.Fprintf(out, "crate: the kept images: %v\n", err)
		return
	}
	main, todo, err := r.shipWork(ctx)
	if err != nil {
		fmt.Fprintf(out, "crate: the kept images: %v\n", err)
		return
	}
	for _, ref := range strings.Fields(refs) {
		if slices.ContainsFunc(todo, func(w shipped) bool { return ref == r.keptApp(w.app.Name, w.hash) }) {
			continue // not yet published: the next start pushes it
		}
		commit, err := lookup(ctx, "image", "inspect", "--format", `{{index .Annotations "`+ship.RevisionKey+`"}}`, ref)
		if errors.Is(err, process.ErrNotKnown) {
			continue // the store has not said what it is: it stays, and the next run asks again
		}
		if err == nil && main != "" && commitID.MatchString(commit) && commit != main {
			if _, err := r.git("merge-base", "--is-ancestor", main, commit); err == nil {
				continue // after the green main: its turn comes
			}
		}
		if _, err := lookup(ctx, "image", "rm", ref); err != nil && !errors.Is(err, process.ErrNotKnown) {
			fmt.Fprintf(out, "crate: the kept image %s is still there: %v\n", ref, err)
		}
	}
}

// busyBudget gives ctx the one budget of waiting for a busy store that a check has, unless it has one (process.EnsureBudget).
// The queue's check (checkRun) takes it at its top, so its run and the builds after it share it; a postsubmit calls run
// directly, and run takes its own.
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
