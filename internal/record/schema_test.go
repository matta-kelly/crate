package record

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// The contract: every line crate writes to its record validates against the change_event schema, version 1, which is
// change-event.schema.json beside record.go, embedded in the binary: crate is its one source.

func contract(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(Schema))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat() // ts is a date-time
	if err := c.AddResource("change-event.json", doc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile("change-event.json")
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// The embedded contract is a schema that compiles, of version 1, and takes the emitters it names.
func TestTheEmbeddedContractNamesItsEmitters(t *testing.T) {
	var doc struct {
		ID         string                             `json:"$id"`
		Properties map[string]struct{ Enum []string } `json:"properties"`
	}
	if err := json.Unmarshal(Schema, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.ID != "change-event/1" {
		t.Errorf("$id = %q", doc.ID)
	}
	for _, want := range []string{"crate", "monkeydo", "renovate", "bootc"} {
		if !slices.Contains(doc.Properties["source"].Enum, want) {
			t.Errorf("source does not allow %q", want)
		}
	}
}

// validate says whether one JSON line, as the record holds it, follows the contract.
func validate(schema *jsonschema.Schema, line []byte) error {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(line))
	if err != nil {
		return err
	}
	return schema.Validate(doc)
}

// lines are the raw lines of the file at path.
func lines(t *testing.T, path string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Split(bytes.TrimSpace(data), []byte("\n"))
}

// Each layer of the gate's record, with the run that layer writes, passing and failing: its lines and its totals all
// validate, and a failing total holds the three things the contract asks of it.
func TestEveryKindOfLineFollowsTheContract(t *testing.T) {
	schema := contract(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "crate", "log.jsonl")

	passes := map[string]Detail{
		LayerIntake:     {Branch: "renovate/x"},
		LayerCheck:      {Changes: []string{sha, strings.Repeat("a", 40)}},
		LayerPostsubmit: {},
		LayerRelease:    {App: "crate", Version: "v8.0.0", Ref: "ghcr.io/o/shop-quadlets@sha256:" + strings.Repeat("b", 64)},
		LayerArtifact:   {App: "tool", Version: "3", Ref: "ghcr.io/o/tool@sha256:" + strings.Repeat("c", 64)},
		LayerMirror:     {},
		LayerCache:      {Ref: "ghcr.io/o/dev"},
		LayerImage:      {App: "os", Version: "12", Ref: "ghcr.io/o/os:12"},
		LayerStatus:     {Branch: "renovate/x"},
	}
	for layer, detail := range passes {
		base := Line{Layer: layer, Repo: "dazoo", System: "crate-dazoo-check-1", Commit: sha}
		// a pass, with steps of its own
		run := Start(path, nil, base)
		run.Step(Hold).End(nil)
		run.Step(Build).For("shop").End(nil)
		run.Append("test:tests/e2e/seal.sh", 3*time.Second, Pass, "")
		run.End(Pass, detail)
		// a fail, from a step and from a check's own step, with the run's output file
		run = Start(path, nil, base)
		run.Output(filepath.Join(dir, "output"))
		run.Step(Setup).End(errors.New("npm ci failed"))
		run.Append("test:tests/e2e/seal.sh", time.Second, Fail, "seal: expected 3 got 4")
		run.End(Fail, Detail{})
		// an error: crate could not judge it
		run = Start(path, nil, base)
		run.Output(filepath.Join(dir, "output"))
		run.End(Error, Detail{Reason: "podman: no space left"})
	}

	// the land run: written by the queue at its verdict, with no run to time it
	land := Line{Run: ID(), Layer: LayerLand, Repo: "dazoo", Commit: sha}
	Append(path, land, Wait, time.Second, Pass, Detail{})
	Append(path, land, Total, 9*time.Second, Pass, Detail{Landed: strings.Repeat("d", 40)})
	// one that no check ran for, and a check that ran less than everything: they pass, and say what did not run
	land.Run = ID()
	Append(path, land, Total, time.Second, Pass, Detail{Landed: strings.Repeat("d", 40), Reason: "no check ran: " + strings.Repeat("a.md ", 200)})
	less := Start(path, nil, Line{Layer: LayerCheck, Repo: "dazoo", Commit: sha})
	less.End(Pass, Detail{Changes: []string{sha}, Reason: "only the checks pins ran"})
	if text, _ := os.ReadFile(path); !bytes.Contains(text, []byte(`"reason":"no check ran: a.md`)) || !bytes.Contains(text, []byte(`"reason":"only the checks pins ran"`)) {
		t.Error("a pass that did less than everything does not say so")
	}
	land.Run = ID()
	Append(path, land, Total, 9*time.Second, Fail, Detail{FailedCheck: "test:a.sh", Reason: "a.sh: boom", LogRef: Ref(filepath.Join(dir, "queue", sha+".log"))})

	all := lines(t, path)
	if len(all) < 30 {
		t.Fatalf("only %d lines were written", len(all))
	}
	for _, l := range all {
		if err := validate(schema, l); err != nil {
			t.Errorf("a line does not follow the contract: %s\n%v", l, err)
		}
	}

	// every layer the record names is one of those: a new layer is a new case here, and a change to the contract
	for layer := range events {
		if layer == LayerLand || layer == LayerWork || layer == LayerAttempt {
			continue
		}
		if _, ok := passes[layer]; !ok {
			t.Errorf("layer %s has no case in this test", layer)
		}
	}
}

// A fail or an error total says what failed, why, and where the run's output is: a file that exists and holds the run.
func TestAFailedTotalNamesItsFailureAndItsOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.jsonl")
	run := Start(path, nil, Line{Layer: LayerCheck, Repo: "dazoo", Commit: sha})
	out := run.Output(filepath.Join(dir, "output"))
	out.Write([]byte("validate: seal.sh\nseal: expected 3 got 4\n"))
	run.Step(Hold).End(nil)
	run.Append("test:tests/e2e/seal.sh", time.Second, Fail, "seal: expected 3 got 4")
	run.Step(Check).EndWith(errors.New("exit 1"), "just: recipe validate failed")
	run.End(Fail, Detail{})

	var total Line
	for _, l := range read(t, path) {
		if l.Step == Total {
			total = l
		}
	}
	if total.FailedCheck != "test:tests/e2e/seal.sh" || total.Reason != "seal: expected 3 got 4" {
		t.Errorf("the total names %q: %q, want the test step", total.FailedCheck, total.Reason)
	}
	host, _ := os.Hostname()
	file := strings.TrimPrefix(total.LogRef, host+":")
	if file == total.LogRef || !filepath.IsAbs(file) {
		t.Fatalf("log_ref = %q, want <node>:<absolute path>", total.LogRef)
	}
	data, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(data), "seal: expected 3 got 4") {
		t.Errorf("the file log_ref names: %q, %v", data, err)
	}
	if filepath.Base(file) != "check-"+total.Run+".log" {
		t.Errorf("the file %s is not this run's alone", file)
	}
}

// A run that writes nothing and fails still has its file, and it says why.
func TestAFailedRunWithNoOutputStillHasItsFile(t *testing.T) {
	dir := t.TempDir()
	run := Start(filepath.Join(dir, "log.jsonl"), nil, Line{Layer: LayerMirror, Repo: "dazoo", Commit: sha})
	run.Output(filepath.Join(dir, "output"))
	run.End(Fail, Detail{FailedCheck: "push", Reason: "github refused the push"})
	total := read(t, filepath.Join(dir, "log.jsonl"))[0]
	data, err := os.ReadFile(strings.TrimPrefix(total.LogRef, mustHost()+":"))
	if err != nil || !strings.Contains(string(data), "github refused the push") {
		t.Errorf("file = %q, %v", data, err)
	}
}

func mustHost() string { h, _ := os.Hostname(); return h }

// The contract bites: a line that breaks it is refused, so the test above proves something.
func TestTheContractRefusesWhatItShould(t *testing.T) {
	schema := contract(t)
	good := Line{SchemaVersion: 1, Ts: "2026-12-10T22:00:00Z", Source: "crate", Event: "landed", Layer: "land", Run: "r", Repo: "dazoo",
		Commit: sha, Step: "total", Verdict: "pass", Landed: sha}
	if err := validate(schema, mustJSON(t, good)); err != nil {
		t.Fatalf("a good line: %v", err)
	}
	for name, bad := range map[string]func(Line) Line{
		"a land that passed, with no landed": func(l Line) Line { l.Landed = ""; return l },
		"a failed total with no reason":      func(l Line) Line { l.Verdict = "fail"; l.FailedCheck = "x"; l.LogRef = "n:/a"; return l },
		"a short sha":                        func(l Line) Line { l.Commit = "5859002"; return l },
		"a layer the contract does not know": func(l Line) Line { l.Layer = "up"; return l },
		"a reason over 500 characters": func(l Line) Line {
			l.Verdict, l.FailedCheck, l.LogRef, l.Reason = "fail", "x", "n:/a", strings.Repeat("x", 501)
			return l
		},
	} {
		if err := validate(schema, mustJSON(t, bad(good))); err == nil {
			t.Errorf("%s: the contract took it", name)
		}
	}
}

func mustJSON(t *testing.T, l Line) []byte {
	t.Helper()
	data, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A member mounts a file of the embedded contract: written whole, left alone when it is the same, replaced when not.
func TestWriteSchemaPutsTheEmbeddedContractOnTheMachine(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path, err := WriteSchema()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, Schema) {
		t.Fatalf("the file: %v", err)
	}
	before, _ := os.Stat(path)
	if again, err := WriteSchema(); err != nil || again != path {
		t.Fatalf("again: %q, %v", again, err)
	}
	if after, _ := os.Stat(path); !os.SameFile(before, after) {
		t.Error("the same bytes were written again")
	}
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteSchema(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, Schema) {
		t.Error("a stale file stays")
	}
}

// Each layer belongs to the event the contract's hops name: a declared image's publish is published, as an artifact's is.
func TestEachLayerHasItsEvent(t *testing.T) {
	want := map[string]string{
		LayerIntake: "proposed", LayerCheck: "landed", LayerLand: "landed", LayerPostsubmit: "landed",
		LayerRelease: "published", LayerArtifact: "published", LayerImage: "published",
		LayerMirror: "operation", LayerCache: "operation", LayerStatus: "operation",
		LayerWork: "operation", LayerAttempt: "operation",
	}
	if len(events) != len(want) {
		t.Errorf("events holds %d layers, want %d", len(events), len(want))
	}
	for layer, event := range want {
		if events[layer] != event {
			t.Errorf("layer %s: event %q, want %q", layer, events[layer], event)
		}
	}
}

// A declared image's published line names the image and its tag as app and version, as an artifact's and a release's do:
// a deploy of it is joined to its publish by that version.
func TestADeclaredImagesPublishNamesItsAppAndVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crate", "log.jsonl")
	run := Start(path, nil, Line{Layer: LayerImage, Repo: "dazoo", Commit: sha})
	run.Step(Push).End(nil)
	run.End(Pass, Detail{App: "zookeeper", Version: "1092", Ref: "ghcr.io/o/zookeeper:1092"})
	got := lines(t, path)
	var total Line
	if err := json.Unmarshal(got[len(got)-1], &total); err != nil {
		t.Fatal(err)
	}
	if total.Step != Total || total.Event != "published" || total.App != "zookeeper" || total.Version != "1092" || total.Ref != "ghcr.io/o/zookeeper:1092" {
		t.Errorf("expected the total to name app zookeeper and version 1092, got %+v", total)
	}
	if err := validate(contract(t), got[len(got)-1]); err != nil {
		t.Error(err)
	}
}

// A version is as a pin names it: a line's version never has a tag's v, so the release's line, the artifact's and a
// node's pin join exactly. The contract refuses a v, and the record takes it off.
func TestAVersionIsAsAPinNamesItNeverWithATagsV(t *testing.T) {
	for in, want := range map[string]string{"v0.9.24": "0.9.24", "v8.1.1": "8.1.1", "tools-v1.2": "1.2", "1092": "1092", "0.9.24": "0.9.24", "vault": "vault"} {
		if got := PinVersion(in); got != want {
			t.Errorf("PinVersion(%q) = %q, want %q", in, got, want)
		}
	}
	path := filepath.Join(t.TempDir(), "crate", "log.jsonl")
	run := Start(path, nil, Line{Layer: LayerRelease, Repo: "dazoo", Commit: sha})
	run.End(Pass, Detail{App: "monkeydo", Version: "v0.9.24"})
	Append(path, Line{Run: ID(), Layer: LayerRelease, Repo: "dazoo", Commit: sha}, Total, time.Second, Pass, Detail{App: "monkeydo", Version: "v0.9.25"})
	schema := contract(t)
	var versions []string
	for _, raw := range lines(t, path) {
		var l Line
		if err := json.Unmarshal(raw, &l); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, l.Version)
		if err := validate(schema, raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
	if strings.Join(versions, " ") != "0.9.24 0.9.25" {
		t.Errorf("expected the versions without their v, got %v", versions)
	}
	if err := validate(schema, []byte(`{"schema_version":1,"ts":"2026-12-11T00:00:00Z","source":"crate","event":"published","layer":"release","run":"a","step":"total","verdict":"pass","repo":"dazoo","commit":"`+sha+`","version":"v0.9.24"}`)); err == nil {
		t.Error("expected the contract to refuse a version with a tag's v")
	}
}

// A registry watcher writes the published line of an image GitHub builds: source and layer registry, seen after it was
// published (observed_at), and its totals need no failed_check, reason or log_ref. crate's own still do.
func TestARegistryWatchersLineFollowsTheContract(t *testing.T) {
	schema := contract(t)
	registry := `{"schema_version":1,"ts":"2026-12-11T00:00:00Z","observed_at":"2026-12-11T00:03:00Z","source":"registry","event":"published","layer":"registry","run":"a","step":"total","verdict":"pass","repo":"dazoo","commit":"` + sha + `","app":"zookeeper","version":"1092","ref":"ghcr.io/o/zookeeper@sha256:` + strings.Repeat("e", 64) + `"}`
	if err := validate(schema, []byte(registry)); err != nil {
		t.Errorf("a registry line: %v", err)
	}
	failed := strings.Replace(strings.Replace(registry, `"verdict":"pass"`, `"verdict":"error"`, 1), `"source":"registry"`, `"source":"%s"`, 1)
	if err := validate(schema, []byte(strings.Replace(failed, "%s", "registry", 1))); err != nil {
		t.Errorf("a registry error total needs no failed_check, reason or log_ref: %v", err)
	}
	if err := validate(schema, []byte(strings.Replace(failed, "%s", "crate", 1))); err == nil {
		t.Error("expected a crate error total with no failed_check, reason and log_ref to be refused")
	}
}
