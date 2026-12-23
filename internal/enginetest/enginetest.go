// Package enginetest gives a package's tests a podman engine of their own (test/engine.sh).
package enginetest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// Start makes the engine and puts it first on PATH, with a slice of the run's own as crate's. end removes both, and waits
// for that. A run that ends in any other way
// (a timeout, a signal, a KILL) closes its end of the pipe, which removes them too.
func Start() (end func()) {
	_, file, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(file), "../../test/engine.sh")
	make := exec.Command(script, "new")
	make.Stderr = os.Stderr
	out, err := make.Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "these tests run on real podman: %v\n", err)
		os.Exit(1)
	}
	dir := strings.TrimSpace(string(out))
	slice := fmt.Sprintf("crate-test-%d", os.Getpid())
	ender := exec.Command(script, "end", dir, slice)
	ender.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // a signal to the run is not one to its clean-up
	held, err := ender.StdinPipe()
	if err == nil {
		err = ender.Start()
	}
	if err != nil {
		panic(err)
	}
	os.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	os.Setenv("CRATE_SLICE", slice)
	return func() {
		_ = held.Close()
		_ = ender.Wait()
	}
}
