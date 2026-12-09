package declaration_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/declaration"
)

const alpine = "docker.io/library/alpine@sha256:0f49f331d9212aff11b932863be4eb01cdf962969aa86dab7d1ee21ac6f5f52b"

// The flat keys: each gives the string `toml_value` in lib/crate.sh gives today, and an absent key gives empty.
// The rows are the crate.toml files test/*.test.sh write, the README's example, and what people do.
func TestEachFlatKeyGivesItsString(t *testing.T) {
	rows := []struct {
		name string
		toml string
		want declaration.Declaration
	}{
		{"crate and image, as hooks.test.sh writes them",
			"crate = \"5\"\nimage = \"" + alpine + "\"\n",
			declaration.Declaration{Crate: "5", Image: alpine}},
		{"a timeout",
			"crate = \"5\"\nimage = \"" + alpine + "\"\ntimeout = \"3\"\n",
			declaration.Declaration{Crate: "5", Image: alpine, Timeout: "3"}},
		{"ship and packages with two folders",
			"crate = \"5\"\nimage = \"" + alpine + "\"\nship = \"npm\"\npackages = \". it\"\n",
			declaration.Declaration{Crate: "5", Image: alpine, Ship: "npm", Packages: ". it"}},
		{"a postsubmit",
			"crate = \"5\"\nimage = \"" + alpine + "\"\nship = \"npm\"\npostsubmit = \"slow\"\n",
			declaration.Declaration{Crate: "5", Image: alpine, Ship: "npm", Postsubmit: "slow"}},
		{"image dev",
			"crate = \"5\"\nimage = \"dev\"\n",
			declaration.Declaration{Crate: "5", Image: "dev"}},
		{"the README's example, with a comment after each value",
			"crate = \"5\"      # the crate.toml version it reads\n" +
				"image = \"dev\"    # its own dev image\n" +
				"timeout = \"900\"  # seconds a check may run\n" +
				"ship = \"npm\"     # how a version ships\n" +
				"packages = \". it\"  # the package folders\n" +
				"postsubmit = \"e2e\" # the slow sets\n" +
				"postsubmit_timeout = \"3600\"  # seconds postsubmit may run\n",
			declaration.Declaration{Crate: "5", Image: "dev", Timeout: "900", Ship: "npm", Packages: ". it", Postsubmit: "e2e", PostsubmitTimeout: "3600"}},
		{"spaces around the equals sign and before the key",
			"  crate   =   \"5\"\n\tship=\"npm\"\n",
			declaration.Declaration{Crate: "5", Ship: "npm"}},
		{"keys in another order, with blank lines between",
			"\nship = \"npm\"\n\n\ncrate = \"5\"\n",
			declaration.Declaration{Crate: "5", Ship: "npm"}},
		{"a name beside the flat keys",
			"crate = \"5\"\nname = \"que-pasa\"\n",
			declaration.Declaration{Crate: "5", Name: "que-pasa"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, err := declaration.Parse([]byte(row.toml))
			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
			got.Dev = declaration.Dev{}
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("expected %+v, got %+v", row.want, got)
			}
		})
	}
}

func TestTheDevTableReadsAsTypedValues(t *testing.T) {
	rows := []struct {
		name string
		toml string
		want declaration.Dev
	}{
		{"every key",
			v5 + "name = \"que-pasa\"\n\n[dev]\nimage = \"example.test/team/custom-dev\"\ncontainerfile = \"docker/Containerfile\"\n" +
				"inputs = [\".crate/pod.yaml\", \"docker/Containerfile\", \"package-lock.json\"]\n",
			declaration.Dev{Image: "example.test/team/custom-dev", Containerfile: "docker/Containerfile",
				Inputs: []string{".crate/pod.yaml", "docker/Containerfile", "package-lock.json"}}},
		{"inputs of one path, over several lines",
			v5 + "[dev]\ninputs = [\n  \"a b/c.txt\",\n]\n",
			declaration.Dev{Inputs: []string{"a b/c.txt"}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, err := declaration.Parse([]byte(row.toml))
			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
			if !reflect.DeepEqual(got.Dev, row.want) {
				t.Errorf("[dev]: expected %+v, got %+v", row.want, got.Dev)
			}
		})
	}
}

func TestAKeyOfTheDevTableIsNotAFlatKey(t *testing.T) {
	got, err := declaration.Parse([]byte("crate = \"5\"\n\n[dev]\nimage = \"example.test/team/custom-dev\"\n"))
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if got.Image != "" || got.Dev.Image != "example.test/team/custom-dev" {
		t.Errorf("expected the flat image empty and [dev] image set, got flat %q and [dev] %q", got.Image, got.Dev.Image)
	}
}

func TestAKeyItDoesNotKnowIsAnErrorThatNamesIt(t *testing.T) {
	rows := []struct{ name, toml, key string }{
		{"a flat key", "crate = \"5\"\nbogus_key = \"x\"\n", "bogus_key"},
		{"a misspelt known key", "crate = \"5\"\nshipp = \"npm\"\n", "shipp"},
		{"a key [dev] no longer has", v5 + "[dev]\nsmoke = \"s\"\n", "smoke"},
		{"a table", "crate = \"5\"\n\n[other]\nx = \"y\"\n", "other"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, err := declaration.Parse([]byte(row.toml))
			if err == nil || !strings.Contains(err.Error(), row.key) {
				t.Errorf("expected an error that names %q, got %v", row.key, err)
			}
		})
	}
}

func TestATextThatIsNotTomlIsAnError(t *testing.T) {
	if _, err := declaration.Parse([]byte("crate = \"1\nthis is not toml")); err == nil {
		t.Error("expected an error for text that is not TOML, got none")
	}
}

// v5 is the version line each crate.toml of this crate starts with.
const v5 = "crate = \"5\"\n"

// The crate key is enforced: a crate.toml of another version, or of none, is refused and says the one it reads.
func TestACrateTomlOfAnotherVersionIsRefused(t *testing.T) {
	for _, text := range []string{"", "image = \"dev\"\n", "crate = \"4\"\n", "crate = \"6\"\n"} {
		if _, err := declaration.Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), `crate = "5"`) {
			t.Errorf("%q: expected an error that names crate = \"5\", got %v", text, err)
		}
	}
}

// [[apps]]: each app the repo runs. Its inputs are its folder, its build and crate.toml, with the shared paths it names.
func TestTheAppsTableReadsAsAListWithItsInputs(t *testing.T) {
	d, err := declaration.Parse([]byte(v5 + "ship = \"npm\"\n" +
		"[[apps]]\nname = \"web\"\nfolder = \"deploy\"\ncommand = \"pnpm dev\"\npublish = \"ghcr.io/o/web\"\ninputs = [\".\"]\n\n" +
		"[[apps]]\nname = \"mcp-odoo\"\nfolder = \"servers/odoo\"\nbuild = \"servers/Containerfile\"\ninputs = [\"lib\", \"crate.toml\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []declaration.App{
		{Name: "web", Folder: "deploy", Command: "pnpm dev", Publish: "ghcr.io/o/web", Shared: []string{"."}},
		{Name: "mcp-odoo", Folder: "servers/odoo", Build: "servers/Containerfile", Shared: []string{"lib", "crate.toml"}},
	}
	if !reflect.DeepEqual(d.Apps, want) {
		t.Fatalf("expected %+v, got %+v", want, d.Apps)
	}
	if got := d.Apps[0].Containerfile(); got != "deploy/Containerfile" {
		t.Errorf("no build: expected the folder's Containerfile, got %s", got)
	}
	if got, want := d.Apps[0].Inputs(), []string{"deploy", "deploy/Containerfile", "crate.toml", "."}; !reflect.DeepEqual(got, want) {
		t.Errorf("the inputs: expected %v, got %v", want, got)
	}
	if got, want := d.Apps[1].Inputs(), []string{"servers/odoo", "servers/Containerfile", "crate.toml", "lib"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the inputs, each once: expected %v, got %v", want, got)
	}
	if !d.Publishes() {
		t.Error("an app with publish: expected the repo to publish")
	}
}

// An [[apps]] crate cannot run is refused, and the error says why.
func TestAnAppCrateCannotRunIsRefused(t *testing.T) {
	for name, row := range map[string]struct{ apps, says string }{
		"no name":                  {"[[apps]]\nfolder = \"d\"\n", "no name"},
		"a name podman refuses":    {"[[apps]]\nname = \"Web\"\nfolder = \"d\"\n", "a-z"},
		"a name that ends in -":    {"[[apps]]\nname = \"web-\"\nfolder = \"d\"\n", "a-z"},
		"two apps of one name":     {"[[apps]]\nname = \"web\"\nfolder = \"a\"\n[[apps]]\nname = \"web\"\nfolder = \"b\"\n", "two [[apps]]"},
		"no folder":                {"[[apps]]\nname = \"web\"\n", "no folder"},
		"a tag on publish":         {"[[apps]]\nname = \"web\"\nfolder = \"d\"\npublish = \"ghcr.io/o/web:1\"\n", "no tag"},
		"a digest on publish":      {"[[apps]]\nname = \"web\"\nfolder = \"d\"\npublish = \"ghcr.io/o/web@sha256:ab\"\n", "no tag"},
		"publish not of its name":  {"[[apps]]\nname = \"web\"\nfolder = \"d\"\npublish = \"ghcr.io/o/site\"\n", "the app's name"},
		"a key [[apps]] never had": {"[[apps]]\nname = \"web\"\nfolder = \"d\"\nbogus = 1\n", "apps.bogus"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := declaration.Parse([]byte(v5 + row.apps)); err == nil || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("expected an error that says %q, got %v", row.says, err)
			}
		})
	}
	if _, err := declaration.Parse([]byte(v5 + "[[apps]]\nname = \"web\"\nfolder = \"d\"\npublish = \"localhost:5000/o/web\"\n")); err != nil {
		t.Errorf("a registry's port is no tag: %v", err)
	}
}

// Version 5 has no [app], no ship = "image" and no inline keys of an app: each is refused with what takes its place.
func TestTheKeysOfTheOldFormAreRefusedWithTheirReplacement(t *testing.T) {
	app := "[[apps]]\nname = \"web\"\nfolder = \"deploy\"\n"
	for name, row := range map[string]struct{ text, says string }{
		"[app]":          {"[app]\nbuild = \"Containerfile\"\n", "declare each app as [[apps]]"},
		"ship = image":   {"ship = \"image\"\n", "an [[apps]] with publish ships its image"},
		"env":            {app + "env = { A = \"1\" }\n", "dev.yaml"},
		"health":         {app + "health = \"true\"\n", "livenessProbe"},
		"ports":          {app + "[[apps.ports]]\nname = \"web\"\nport = 3000\n", "named ports"},
		"needs":          {app + "needs = [\"A\"]\n", "secretKeyRef"},
		"quadlets":       {app + "quadlets = \"q\"\n", "prod.yaml"},
		"deploy":         {app + "deploy = \"deploy\"\n", "folder names"},
		"[app] before 5": {"crate = \"4\"\n[app]\ndeploy = \"deploy\"\n", "[[apps]]"},
	} {
		t.Run(name, func(t *testing.T) {
			text := row.text
			if !strings.HasPrefix(text, "crate = ") {
				text = v5 + text
			}
			_, err := declaration.Parse([]byte(text))
			if err == nil || !strings.Contains(err.Error(), "is gone") || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("expected an error that says what replaces it (%q), got %v", row.says, err)
			}
		})
	}
}

// ship names only how a version ships: an [[artifacts]] needs one, and apps ship beside it.
func TestArtifactsNeedAShipAndAppsShipBesideIt(t *testing.T) {
	artifact := "[[artifacts]]\npublish = \"ghcr.io/o/tool\"\ncontainerfile = \"C\"\n"
	if _, err := declaration.Parse([]byte(v5 + artifact)); err == nil || !strings.Contains(err.Error(), "makes none") {
		t.Errorf("an artifact with no ship: expected it refused, got %v", err)
	}
	d, err := declaration.Parse([]byte(v5 + "ship = \"npm\"\n" + artifact + "[[apps]]\nname = \"web\"\nfolder = \"d\"\npublish = \"ghcr.io/o/web\"\n"))
	if err != nil || !d.Publishes() || d.Ship != "npm" {
		t.Errorf("ship = \"npm\" beside an app that publishes: expected both, got %+v, %v", d, err)
	}
}

// batch is the most changes the merge queue checks in one run: its value, DefaultBatch when absent, and a count
// below 1 refused.
func TestBatchIsACountOfChanges(t *testing.T) {
	d, err := declaration.Parse([]byte(v5 + "batch = 2\n"))
	if err != nil || d.BatchSize() != 2 {
		t.Errorf("batch = 2: expected 2, got %d, %v", d.BatchSize(), err)
	}
	d, err = declaration.Parse([]byte("crate = \"5\"\n"))
	if err != nil || d.BatchSize() != declaration.DefaultBatch {
		t.Errorf("no batch: expected %d, got %d, %v", declaration.DefaultBatch, d.BatchSize(), err)
	}
	if _, err := declaration.Parse([]byte(v5 + "batch = -1\n")); err == nil || !strings.Contains(err.Error(), "batch") {
		t.Errorf("batch = -1: expected an error that names batch, got %v", err)
	}
}

// [[images]] reads as a list of images, each with its publish, containerfile, inputs and point.
func TestTheImageTableReadsAsAList(t *testing.T) {
	d, err := declaration.Parse([]byte(v5 + "[[images]]\npublish = \"ghcr.io/o/a\"\ncontainerfile = \"a/Containerfile\"\ninputs = [\"a\"]\npoint = \"latest\"\n\n" +
		"[[images]]\npublish = \"ghcr.io/o/b\"\ncontainerfile = \"b.Containerfile\"\ninputs = [\"b.Containerfile\", \"b\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Images) != 2 || d.Images[0].Point != "latest" || d.Images[1].Inputs[1] != "b" {
		t.Errorf("images: %+v", d.Images)
	}
}

// An [[images]] crate cannot build is refused, and the error says why.
func TestAnImageCrateCannotBuildIsRefused(t *testing.T) {
	for want, body := range map[string]string{
		"has no publish":              "[[images]]\ncontainerfile = \"C\"\ninputs = [\"C\"]\n",
		"has a tag":                   "[[images]]\npublish = \"ghcr.io/o/a:1\"\ncontainerfile = \"C\"\ninputs = [\"C\"]\n",
		"has no containerfile":        "[[images]]\npublish = \"ghcr.io/o/a\"\ninputs = [\"C\"]\n",
		"has no inputs":               "[[images]]\npublish = \"ghcr.io/o/a\"\ncontainerfile = \"C\"\n",
		"leave out its containerfile": "[[images]]\npublish = \"ghcr.io/o/a\"\ncontainerfile = \"x/C\"\ninputs = [\"y\"]\n",
		"two [[images]] publish":      "[[images]]\npublish = \"ghcr.io/o/a\"\ncontainerfile = \"C\"\ninputs = [\"C\"]\n[[images]]\npublish = \"ghcr.io/o/a\"\ncontainerfile = \"C\"\ninputs = [\"C\"]\n",
	} {
		if _, err := declaration.Parse([]byte(v5 + body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
	if _, err := declaration.Parse([]byte(v5 + "[[images]]\npublish = \"localhost:5000/o/a\"\ncontainerfile = \"x/C\"\ninputs = [\"x\"]\n")); err != nil {
		t.Errorf("a registry's port is not a tag, and a folder covers its containerfile: %v", err)
	}
}
