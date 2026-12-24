package fetch_test

import (
	"os"
	"testing"

	"github.com/matta-kelly/crate/internal/enginetest"
)

func TestMain(m *testing.M) {
	end := enginetest.Start()
	code := m.Run()
	end()
	os.Exit(code)
}
