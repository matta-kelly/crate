// Package declaration reads a repo's crate.toml.
package declaration

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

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

// Port is one of the app's ports: its name, the label of its route, and its number inside the app.
type Port struct {
	Name string `toml:"name"`
	Port int    `toml:"port"`
}

// App is the [app] table: how the repo's app runs. build is the image that ships, which a check and postsubmit
// run as production does; command is the dev server, which a person's workspace and an attempt run in the dev
// image; health is the command run inside the app that says it is ready, as a quadlet's HealthCmd; env is the
// built app's env in crate's runs; ports are its ports, the first the workspace's own host. needs is the shape of
// the app's binding: the env each place that runs it must give (the workspace by [tools] env or up -e, a check by
// env, production by its own), and without which the built image refuses to start. publish is the repository the
// image ships to when ship is "image", and quadlets the folder of its run files, which ship beside it.
//
// deploy is the folder of the app's definition, in place of build's env, health, ports, needs and quadlets:
// app.yaml, how the app runs everywhere, and each deploy's values, dev.yaml and prod.yaml. Its definition holds
// the health, the ports and each key a deploy must give; build is the image it runs in a check, command the dev
// server it runs in a workspace, and app.yaml with prod.yaml are the run files that ship beside the image.
type App struct {
	Build    string            `toml:"build"`
	Command  string            `toml:"command"`
	Health   string            `toml:"health"`
	Env      map[string]string `toml:"env"`
	Ports    []Port            `toml:"ports"`
	Needs    []string          `toml:"needs"`
	Publish  string            `toml:"publish"`
	Quadlets string            `toml:"quadlets"`
	Deploy   string            `toml:"deploy"`
}

// ShipImage is the ship that publishes the image a check built and ran, with its run files beside it.
const ShipImage = "image"

// ShipsImage says the repo ships its app's image.
func (d Declaration) ShipsImage() bool { return d.Ship == ShipImage }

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
	App               App        `toml:"app"`
	Images            []Image    `toml:"images"`
	Artifacts         []Artifact `toml:"artifacts"`
}

// PackageList is the package folders, "." when packages names none.
func (d Declaration) PackageList() []string {
	if p := strings.Fields(d.Packages); len(p) > 0 {
		return p
	}
	return []string{"."}
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Parse reads the text of a crate.toml. A key it does not know is an error that names it.
func Parse(data []byte) (Declaration, error) {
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
	if err := checkImages(d.Images); err != nil {
		return Declaration{}, err
	}
	if err := checkArtifacts(d); err != nil {
		return Declaration{}, err
	}
	if d.Batch < 0 {
		return Declaration{}, fmt.Errorf("crate.toml: batch is %d: expected a count of changes, 1 or more", d.Batch)
	}
	if d.App.Deploy != "" {
		var held []string
		for key, set := range map[string]bool{"env": d.App.Env != nil, "health": d.App.Health != "", "ports": d.App.Ports != nil,
			"needs": d.App.Needs != nil, "quadlets": d.App.Quadlets != ""} {
			if set {
				held = append(held, key)
			}
		}
		if len(held) > 0 {
			sort.Strings(held)
			return Declaration{}, fmt.Errorf("crate.toml: [app] deploy holds the app's definition; [app] %s goes, as its app.yaml and dev.yaml hold it", strings.Join(held, ", "))
		}
	}
	if d.App.Build != "" && d.App.Deploy == "" && len(d.App.Ports) == 0 {
		return Declaration{}, fmt.Errorf("crate.toml: [app] build has no [[app.ports]]: a built app must say the port it serves")
	}
	if d.Ship == ShipImage {
		var missing []string
		runFiles := d.App.Quadlets
		if d.App.Deploy != "" {
			runFiles = d.App.Deploy
		}
		for key, value := range map[string]string{"[app] build": d.App.Build, "[app] publish": d.App.Publish, "[app] quadlets or deploy": runFiles} {
			if value == "" {
				missing = append(missing, key)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			return Declaration{}, fmt.Errorf("crate.toml: ship = %q needs %s: the image, where it ships, and its run files", ShipImage, strings.Join(missing, ", "))
		}
		if strings.Contains(d.App.Publish, "@") || strings.Contains(d.App.Publish[strings.LastIndex(d.App.Publish, "/")+1:], ":") {
			return Declaration{}, fmt.Errorf("crate.toml: [app] publish %q: expected a repository with no tag; crate tags each image by its commit", d.App.Publish)
		}
	} else if d.App.Publish != "" || d.App.Quadlets != "" {
		return Declaration{}, fmt.Errorf("crate.toml: [app] publish and quadlets are the image's ship; expected ship = %q", ShipImage)
	}
	for _, need := range d.App.Needs {
		if !envName.MatchString(need) {
			return Declaration{}, fmt.Errorf("crate.toml: [app] needs %q: expected an env name (A-Z, a-z, 0-9 and _, not first a digit)", need)
		}
	}
	for _, p := range d.App.Ports {
		if p.Name == "" || p.Port < 1 || p.Port > 65535 {
			return Declaration{}, fmt.Errorf("crate.toml: [[app.ports]] %q %d: expected a name and a port from 1 to 65535", p.Name, p.Port)
		}
	}
	return d, nil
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
		case d.Ship == "" || d.ShipsImage():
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
