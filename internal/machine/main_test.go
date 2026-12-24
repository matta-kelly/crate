package machine_test

import (
	"os"
	"testing"

	"github.com/matta-kelly/crate/internal/enginetest"
)

func TestMain(m *testing.M) {
	if os.Getenv(helperMarker) != "" { // a helper process of a test, which the engine of its run is on PATH for
		os.Exit(m.Run())
	}
	end := enginetest.Start()
	code := m.Run()
	end()
	os.Exit(code)
}
