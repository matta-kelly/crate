// Package declaration reads a repo's crate.toml.
package declaration

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/pelletier/go-toml/v2"
)

// Dev is the [dev] table. A key it does not hold is empty.
type Dev struct {
	Image         string   `toml:"image"`
	Containerfile string   `toml:"containerfile"`
	Inputs        []string `toml:"inputs"`
}

// Tools is the [tools] table: the tools member's env, the checkout's volumes, the setup that runs in it, and fetch, the
// command that prints what a check reads from a private registry, for crate to fetch before it runs.
//
// The queue fills its volumes with setup once, with no service there and a read-only checkout, and each check starts from them.
// A setup that needs more (it migrates a database) fails then, and so it runs in each check. One that hides its failure
// (|| true) passes with its work not done, and the check meets that: setup must fail when it could not do its work.
type Tools struct {
	Env     map[string]string `toml:"env"`
	Volumes any               `toml:"volumes"`
	Setup   string            `toml:"setup"`
	Fetch   string            `toml:"fetch"`
}

// Folders is [tools] volumes as the checkout's folders. An absent key is no folders, and the caller's
// default; a key that is not a list of strings is an error that names it.
func (t Tools) Folders() ([]string, error) {
	switch v := t.Volumes.(type) {
	case nil:
		return nil, nil
	case []any:
		folders := make([]string, len(v))
		for i, e := range v {
			folder, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("crate.toml: [tools] volumes: %v is not a folder", e)
			}
			folders[i] = folder
		}
		return folders, nil
	default:
		return nil, fmt.Errorf("crate.toml: [tools] volumes is %v: expected a list of the checkout's folders", v)
	}
}

// App is one [[apps]]: an app the repo runs, each its own Pod, built, played and shipped on its own. name names it
// everywhere: its Pod, its alias on a system's network, its image and its pin line, so it is unique across the fleet,
// and path.Base(publish) is it. folder holds its definition: app.yaml, how it runs everywhere, and each deploy's values,
// dev.yaml and prod.yaml (with <name>.kube, its own unit settings, when it ships). build is the image that ships,
// which a check and postsubmit run as production does; command is the dev server a person's workspace and an attempt
// run in the dev image; publish is the repository the image ships to, with no tag, and an app with none never ships.
// inputs are the shared paths it reads beyond its own (Inputs): a change to one of them builds and plays it again. reload says
// that its command takes edits by itself: a workspace then leaves it alone when they change.
type App struct {
	Name    string   `toml:"name"`
	Folder  string   `toml:"folder"`
	Build   string   `toml:"build"`
	Command string   `toml:"command"`
	Publish string   `toml:"publish"`
	Shared  []string `toml:"inputs"`
	Reload  bool     `toml:"reload"`
}

// Containerfile is the app's build: build, or the folder's Containerfile when it names none.
func (a App) Containerfile() string {
	if a.Build != "" {
		return a.Build
	}
	return path.Join(a.Folder, "Containerfile")
}

// Inputs is every path the app is made from: its folder, its build, crate.toml, and the shared paths it names. Only a
// change to one of them builds it again, and its tag is the build number of the last main that changed one.
func (a App) Inputs() []string {
	inputs := []string{a.Folder, a.Containerfile(), File}
	for _, in := range a.Shared {
		if !slices.Contains(inputs, in) {
			inputs = append(inputs, in)
		}
	}
	return inputs
}

// File is the declaration's path in the repo.
const File = "crate.toml"

// Version is the one value of the crate key this crate reads. Version 5 declares each app as [[apps]].
const Version = "5"

// Image is one [[images]]: an image the repo builds from its own files and publishes, for a node or another repo to
// pin (internal/gate/images.go).
type Image struct {
	Publish       string   `toml:"publish"`       // its repository, with no tag
	Containerfile string   `toml:"containerfile"` // its recipe, a path in the repo; the repo's tree is the build's context
	Inputs        []string `toml:"inputs"`        // the paths whose files make it: only a change to one of them builds it again
	Point         string   `toml:"point"`         // a tag that follows its newest build, for a reader that takes no pin; "" for none
	Test          string   `toml:"test"`          // a shell command run in each build, with no network, on the commit's tree: it must pass
}

// Artifact is one [[artifacts]]: a program the repo builds at each version of one of its packages and publishes as an
// OCI artifact, for a node to pin (internal/gate/artifacts.go).
type Artifact struct {
	Publish       string `toml:"publish"`       // its repository, with no tag: each version is one
	Containerfile string `toml:"containerfile"` // its recipe, a path in the repo: the files of its last stage are the artifact
	Package       string `toml:"package"`       // the package whose versions it ships, one of packages; "" for "."
}

// Pkg is the package whose versions the artifact ships.
func (a Artifact) Pkg() string {
	if a.Package == "" {
		return "."
	}
	return a.Package
}

// Declaration is a crate.toml. A flat key it does not hold is empty.
type Declaration struct {
	Crate             string     `toml:"crate"`
	Image             string     `toml:"image"`
	Timeout           string     `toml:"timeout"`
	Ship              string     `toml:"ship"`
	Packages          string     `toml:"packages"`
	Postsubmit        string     `toml:"postsubmit"`
	PostsubmitTimeout string     `toml:"postsubmit_timeout"`
	Batch             int        `toml:"batch"`
	Name              string     `toml:"name"`
	Services          string     `toml:"services"`
	Dev               Dev        `toml:"dev"`
	Tools             Tools      `toml:"tools"`
	Apps              []App      `toml:"apps"`
	Images            []Image    `toml:"images"`
	Artifacts         []Artifact `toml:"artifacts"`
	Changes           []Change   `toml:"changes"`
}

// PackageList is the package folders, "." when packages names none.
func (d Declaration) PackageList() []string {
	if p := strings.Fields(d.Packages); len(p) > 0 {
		return p
	}
	return []string{"."}
}

// Load reads the crate.toml of the checkout dir; one with none has an empty one. A wrong one is the change's fault.
func Load(dir string) (Declaration, error) {
	data, err := os.ReadFile(filepath.Join(dir, File))
	if errors.Is(err, os.ErrNotExist) {
		return Declaration{}, nil
	}
	if err != nil {
		return Declaration{}, err
	}
	decl, err := Parse(data)
	return decl, fault.Change(err)
}

// Parse reads the text of a crate.toml. A key it does not know is an error that names it, and a key of an older
// version an error that names its replacement.
func Parse(data []byte) (Declaration, error) {
	if err := checkRemoved(data); err != nil {
		return Declaration{}, err
	}
	var d Declaration
	dec := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		var unknown *toml.StrictMissingError
		if errors.As(err, &unknown) {
			keys := make([]string, len(unknown.Errors))
			for i, e := range unknown.Errors {
				keys[i] = strings.Join(e.Key(), ".")
			}
			return Declaration{}, fmt.Errorf("crate.toml: unknown key %s", strings.Join(keys, ", "))
		}
		return Declaration{}, fmt.Errorf("crate.toml: %w", err)
	}
	if d.Crate != Version {
		return Declaration{}, fmt.Errorf("crate.toml: crate = %q: this crate reads crate = %q, which declares each app as [[apps]]", d.Crate, Version)
	}
	if err := checkImages(d.Images); err != nil {
		return Declaration{}, err
	}
	if err := checkArtifacts(d); err != nil {
		return Declaration{}, err
	}
	if err := checkApps(d.Apps); err != nil {
		return Declaration{}, err
	}
	if err := checkChanges(d.Changes); err != nil {
		return Declaration{}, err
	}
	if d.Batch < 0 {
		return Declaration{}, fmt.Errorf("crate.toml: batch is %d: expected a count of changes, 1 or more", d.Batch)
	}
	return d, nil
}

// removed is each key an [[apps]] no longer takes, with what holds it now.
var removed = map[string]string{
	"env":      "the app's values are its folder's dev.yaml (a workspace and a check) and prod.yaml (production)",
	"health":   "the app's health is the livenessProbe of the first container in its folder's app.yaml",
	"ports":    "the app's ports are the named ports of the first container in its folder's app.yaml",
	"needs":    "each key the app needs is the one its folder's app.yaml names (configMapKeyRef, secretKeyRef)",
	"quadlets": "the app's run files are its folder's app.yaml and prod.yaml, with its own <name>.kube",
	"deploy":   "folder names the app's definition",
}

// checkRemoved refuses the keys an older version of crate.toml had, each with what takes its place.
func checkRemoved(data []byte) error {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil // the strict decode names the error
	}
	if _, ok := raw["app"]; ok {
		return fmt.Errorf("crate.toml: [app] is gone: declare each app as [[apps]] (name, folder, build, command, publish, inputs), its folder holding its app.yaml and dev.yaml")
	}
	if raw["ship"] == "image" {
		return fmt.Errorf("crate.toml: ship = \"image\" is gone: an [[apps]] with publish ships its image; ship names only how a version ships (npm, source)")
	}
	apps, _ := raw["apps"].([]any)
	for _, a := range apps {
		app, _ := a.(map[string]any)
		keys := make([]string, 0, len(app))
		for key := range app {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if instead, ok := removed[key]; ok {
				return fmt.Errorf("crate.toml: [[apps]] %s is gone: %s", key, instead)
			}
		}
	}
	return nil
}

var appName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// checkApps refuses an [[apps]] crate cannot run: one with no name or a name two apps share, a name that is not one
// podman and a registry both take, no folder, or a publish with a tag or whose last part is not its name.
func checkApps(apps []App) error {
	seen := map[string]bool{}
	for _, a := range apps {
		switch {
		case a.Name == "":
			return fmt.Errorf("crate.toml: an [[apps]] has no name")
		case !appName.MatchString(a.Name):
			return fmt.Errorf("crate.toml: [[apps]] name %q: expected a-z, 0-9 and -, not first or last a -", a.Name)
		case seen[a.Name]:
			return fmt.Errorf("crate.toml: two [[apps]] are named %s", a.Name)
		case a.Folder == "":
			return fmt.Errorf("crate.toml: [[apps]] %s has no folder: the folder of its app.yaml and dev.yaml", a.Name)
		case a.Publish != "" && (strings.Contains(a.Publish, "@") || strings.Contains(path.Base(a.Publish), ":")):
			return fmt.Errorf("crate.toml: [[apps]] %s publish %s: expected a repository with no tag; crate tags each build", a.Name, a.Publish)
		case a.Publish != "" && path.Base(a.Publish) != a.Name:
			return fmt.Errorf("crate.toml: [[apps]] %s publish %s: its last part must be the app's name, %s", a.Name, a.Publish, a.Name)
		}
		seen[a.Name] = true
	}
	return nil
}

// Publishes says one of the apps ships its image.
func (d Declaration) Publishes() bool {
	return slices.ContainsFunc(d.Apps, func(a App) bool { return a.Publish != "" })
}

// DefaultBatch is the most changes the merge queue checks in one run when crate.toml names no batch.
const DefaultBatch = 4

// BatchSize is the most changes the merge queue checks in one run: batch, or DefaultBatch when it names none.
func (d Declaration) BatchSize() int {
	if d.Batch > 0 {
		return d.Batch
	}
	return DefaultBatch
}

// checkImages refuses an [[images]] crate cannot build: one with no publish, a publish with a tag, no containerfile, no
// inputs or inputs that leave out its containerfile, or a publish two images share.
func checkImages(images []Image) error {
	seen := map[string]bool{}
	for _, img := range images {
		switch {
		case img.Publish == "":
			return fmt.Errorf("crate.toml: an [[images]] has no publish: its repository")
		case strings.Contains(img.Publish[strings.LastIndex(img.Publish, "/")+1:], ":"):
			return fmt.Errorf("crate.toml: [[images]] publish %s has a tag: crate tags each build", img.Publish)
		case seen[img.Publish]:
			return fmt.Errorf("crate.toml: two [[images]] publish %s", img.Publish)
		case img.Containerfile == "":
			return fmt.Errorf("crate.toml: [[images]] %s has no containerfile", img.Publish)
		case len(img.Inputs) == 0:
			return fmt.Errorf("crate.toml: [[images]] %s has no inputs: the files it is built from", img.Publish)
		case !covers(img.Inputs, img.Containerfile):
			return fmt.Errorf("crate.toml: [[images]] %s inputs leave out its containerfile %s", img.Publish, img.Containerfile)
		}
		seen[img.Publish] = true
	}
	return nil
}

func checkArtifacts(d Declaration) error {
	seen := map[string]bool{}
	for _, a := range d.Artifacts {
		switch {
		case a.Publish == "":
			return fmt.Errorf("crate.toml: an [[artifacts]] has no publish: its repository")
		case strings.Contains(a.Publish[strings.LastIndex(a.Publish, "/")+1:], ":"):
			return fmt.Errorf("crate.toml: [[artifacts]] publish %s has a tag: crate tags each version", a.Publish)
		case seen[a.Publish]:
			return fmt.Errorf("crate.toml: two [[artifacts]] publish %s", a.Publish)
		case a.Containerfile == "":
			return fmt.Errorf("crate.toml: [[artifacts]] %s has no containerfile", a.Publish)
		case d.Ship == "":
			return fmt.Errorf("crate.toml: [[artifacts]] %s ships a version, and ship = %q makes none", a.Publish, d.Ship)
		case !slices.Contains(d.PackageList(), a.Pkg()):
			return fmt.Errorf("crate.toml: [[artifacts]] %s ships package %s, which packages does not name", a.Publish, a.Pkg())
		}
		seen[a.Publish] = true
	}
	return nil
}

// covers says one of the paths is file, or a folder that holds it.
func covers(paths []string, file string) bool {
	for _, p := range paths {
		p = strings.TrimSuffix(p, "/")
		if p == file || strings.HasPrefix(file, p+"/") {
			return true
		}
	}
	return false
}
