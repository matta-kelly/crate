package devimage_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/devimage"
)

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return string(b)
}

// Of names the image and the hash Local makes, so the cache and the check speak of one tag.
func TestOfNamesTheTagLocalMakes(t *testing.T) {
	root, _ := given(t)
	o := devimage.Options{Root: root, Stderr: &bytes.Buffer{}}
	image, hash, err := devimage.Of(o)
	if err != nil {
		t.Fatal(err)
	}
	tag, _, err := devimage.Local(context.Background(), o, "")
	if err != nil || tag != image+":"+hash {
		t.Errorf("expected Local's tag %s:%s, got %q, %v", image, hash, tag, err)
	}
}

// holds puts tags in the stand-in store, as a build or a pull does.
func holds(t *testing.T, tags ...string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(os.Getenv("T"), "local"), []byte(strings.Join(tags, "\n")+"\n"), 0o644))
}

// Local notes the image it makes in the ledger, and Held gives those the store holds: by name, and never from a listing
// of the store (the stand-in podman fails a listing). No candidate, no other tag, no other image.
func TestHeldGivesTheImagesHashesLocalNotedAlone(t *testing.T) {
	root, calls := given(t)
	o := devimage.Options{Root: root, Stderr: &bytes.Buffer{}}
	image, hash, err := devimage.Of(o)
	must(t, err)
	if _, _, err := devimage.Local(context.Background(), o, ""); err != nil {
		t.Fatal(err)
	}
	holds(t, image+":"+hash, image+":0123456789abcdef", image+":"+hash+"-candidate", image+":main",
		"ghcr.io/matta-kelly/other-dev:fedcba9876543210")
	got, err := devimage.Held(context.Background(), image)
	if err != nil || !slices.Equal(got, []string{hash}) {
		t.Errorf("expected [%s], got %v, %v", hash, got, err)
	}
	if strings.Contains(read(t, calls), "podman images") {
		t.Errorf("expected no listing of the store, got\n%s", read(t, calls))
	}
}

// An image the store no longer holds leaves the ledger, so Held does not ask for it again.
func TestHeldForgetsWhatTheStoreLost(t *testing.T) {
	root, calls := given(t)
	o := devimage.Options{Root: root, Stderr: &bytes.Buffer{}}
	image, hash, err := devimage.Of(o)
	must(t, err)
	if _, _, err := devimage.Local(context.Background(), o, ""); err != nil {
		t.Fatal(err)
	}
	holds(t) // a prune took it
	if got, err := devimage.Held(context.Background(), image); err != nil || len(got) != 0 {
		t.Fatalf("expected none, got %v, %v", got, err)
	}
	asked := "podman image exists " + image + ":" + hash
	before := strings.Count(read(t, calls), asked)
	if _, err := devimage.Held(context.Background(), image); err != nil || strings.Count(read(t, calls), asked) != before {
		t.Errorf("expected the forgotten hash not to be asked for again, got\n%s", read(t, calls))
	}
}

// A ledger that is missing is an empty one, and one that is corrupt is made again empty with a line on the record: no
// call fails, and nothing needs a hand fix.
func TestACorruptLedgerIsMadeAgainEmptyAndSaidOnTheRecord(t *testing.T) {
	root, _ := given(t)
	o := devimage.Options{Root: root, Stderr: &bytes.Buffer{}}
	image, _, err := devimage.Of(o)
	must(t, err)
	if got, err := devimage.Held(context.Background(), image); err != nil || len(got) != 0 {
		t.Fatalf("a missing ledger: expected none, got %v, %v", got, err)
	}
	dir := filepath.Join(os.Getenv("XDG_STATE_HOME"), "crate")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "dev-images"), []byte(image+":0123456789abcdef\n\x00garbage\n"), 0o644))
	if got, err := devimage.Held(context.Background(), image); err != nil || len(got) != 0 {
		t.Fatalf("a corrupt ledger: expected none and no error, got %v, %v", got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "dev-images")); len(b) != 0 {
		t.Errorf("expected the ledger empty, got %q", b)
	}
	log := read(t, filepath.Join(dir, "log.jsonl"))
	if !strings.Contains(log, `"step":"held"`) || !strings.Contains(log, `"verdict":"error"`) || !strings.Contains(log, "made again empty") {
		t.Errorf("expected a held error line on the record, got\n%s", log)
	}
	// and it works again
	if _, _, err := devimage.Local(context.Background(), o, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := devimage.Held(context.Background(), image); err != nil || len(got) != 1 {
		t.Errorf("expected the new image held, got %v, %v", got, err)
	}
}

// A registry with a port keeps it: the tag is what follows the last colon.
func TestHeldKeepsARegistrysPort(t *testing.T) {
	_, _ = given(t)
	image := "localhost:5000/o/que-pasa-dev"
	must(t, os.MkdirAll(filepath.Join(os.Getenv("XDG_STATE_HOME"), "crate"), 0o755))
	must(t, os.WriteFile(filepath.Join(os.Getenv("XDG_STATE_HOME"), "crate", "dev-images"), []byte(image+":0123456789abcdef\n"), 0o644))
	holds(t, image+":0123456789abcdef")
	got, err := devimage.Held(context.Background(), image)
	if err != nil || !slices.Equal(got, []string{"0123456789abcdef"}) {
		t.Errorf("expected [0123456789abcdef], got %v, %v", got, err)
	}
}

// A store that cannot answer is an error that carries podman's own message and the call's name, so its cause is read,
// not guessed.
func TestHeldFailsWithPodmansMessage(t *testing.T) {
	root, _ := given(t)
	o := devimage.Options{Root: root, Stderr: &bytes.Buffer{}}
	image, _, err := devimage.Of(o)
	must(t, err)
	if _, _, err := devimage.Local(context.Background(), o, ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EXISTS_ERR", "Error: cannot open the store")
	if _, err := devimage.Held(context.Background(), image); err == nil || !strings.Contains(err.Error(), "podman image exists") {
		t.Errorf("expected an error that names podman image exists, got %v", err)
	}
}

// A new image takes the place of the repo's older ones in the store: Local removes them by the ledger, never from a
// listing, and the ledger then holds the new one alone.
func TestLocalDropsTheOlderImagesByTheLedger(t *testing.T) {
	root, calls := given(t)
	o := devimage.Options{Root: root, Stderr: &bytes.Buffer{}}
	image, hash, err := devimage.Of(o)
	must(t, err)
	old := image + ":0123456789abcdef"
	must(t, os.MkdirAll(filepath.Join(os.Getenv("XDG_STATE_HOME"), "crate"), 0o755))
	must(t, os.WriteFile(filepath.Join(os.Getenv("XDG_STATE_HOME"), "crate", "dev-images"), []byte(old+"\n"), 0o644))
	holds(t, old)
	if _, _, err := devimage.Local(context.Background(), o, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, calls), "podman image rm "+old+"\n") {
		t.Errorf("expected the older image removed, got\n%s", read(t, calls))
	}
	if got, err := devimage.Held(context.Background(), image); err != nil || !slices.Equal(got, []string{hash}) {
		t.Errorf("expected only [%s] held, got %v, %v", hash, got, err)
	}
}

// Push sends the image by its hash, and Point sends it again as :main, each with the login it is given and with podman
// alone: no skopeo on the machine that writes.
func TestPushAndPointSendTheImageWithPodmanAlone(t *testing.T) {
	_, calls := given(t)
	image, hash, auth := "ghcr.io/matta-kelly/que-pasa-dev", "0123456789abcdef", "/run/push-auth.json"
	must(t, devimage.Push(image, hash, auth, &bytes.Buffer{}))
	must(t, devimage.Point(image, hash, auth, &bytes.Buffer{}))
	want := "podman push --quiet --authfile " + auth + " " + image + ":" + hash + " " + image + ":" + hash + "\n" +
		"podman push --quiet --authfile " + auth + " " + image + ":" + hash + " " + image + ":main\n"
	if got := read(t, calls); got != want {
		t.Errorf("the calls: expected\n%s\ngot\n%s", want, got)
	}
}

// A registry on this machine is spoken to over plain HTTP; any other over TLS.
func TestALocalRegistryIsPlainHTTP(t *testing.T) {
	_, calls := given(t)
	must(t, devimage.Push("localhost:5000/o/x-dev", "0123456789abcdef", "", &bytes.Buffer{}))
	must(t, devimage.Push("ghcr.io/o/x-dev", "0123456789abcdef", "", &bytes.Buffer{}))
	for _, l := range strings.Split(read(t, calls), "\n") {
		plain := strings.Contains(l, "--tls-verify=false")
		if strings.Contains(l, "localhost:5000") != plain {
			t.Errorf("expected --tls-verify=false only for localhost: %q", l)
		}
	}
}
