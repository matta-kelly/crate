package system_test

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/enginetest"
)

// parallelism is how many of the package's tests run at once: a number of the work's own, not the machine's CPU count.
// Each test is podman calls that wait on the store's locks and the engine, so more of them than this only wait longer. A
// person's own -parallel stays.
const parallelism = 8

func TestMain(m *testing.M) {
	flag.Parse()
	given := false
	flag.Visit(func(f *flag.Flag) { given = given || f.Name == "test.parallel" })
	if !given {
		_ = flag.Set("test.parallel", strconv.Itoa(parallelism))
	}
	end := enginetest.Start()
	state, err := os.MkdirTemp("", "crate-system-state-") // the notes and locks of the changes these tests make
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_STATE_HOME", state)
	os.Setenv("CRATE_MACHINE", filepath.Join(state, "none.toml")) // what this machine says is no part of a test
	code := m.Run()
	end()
	os.RemoveAll(state)
	os.Exit(code)
}

// leftovers are the names of the containers, pods, volumes, networks and secrets of this world that podman still holds:
// those named as the world is, or by its name and a dash or a dot.
func (w *world) leftovers() []string {
	w.t.Helper()
	own := regexp.MustCompile("^" + regexp.QuoteMeta(w.name) + "([-.]|$)")
	var found []string
	for _, list := range [][]string{{"ps", "-a", "--format", "{{.Names}}"}, {"pod", "ls", "--format", "{{.Name}}"},
		{"volume", "ls", "--format", "{{.Name}}"}, {"network", "ls", "--format", "{{.Name}}"}, {"secret", "ls", "--format", "{{.Name}}"}} {
		out, err := exec.Command("podman", list...).Output()
		if err != nil {
			w.t.Fatalf("podman %v: %v", list, err)
		}
		for _, name := range strings.Fields(string(out)) {
			if own.MatchString(name) {
				found = append(found, name)
			}
		}
	}
	return found
}
