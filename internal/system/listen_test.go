package system_test

// A service is there for setup and for the command once its port is.

import (
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/system"
)

// slowService is a service whose port comes seconds after its start. Until then it has one on its loopback, as some
// databases do while they make themselves.
func slowService(image, ports string) string {
	return `apiVersion: v1
kind: Pod
metadata:
  name: WORKSPACE-postgres
spec:
  containers:
    - name: postgres
      image: ` + image + `
      imagePullPolicy: Never
      ` + ports + `
      command: ["sh", "-c", "trap 'exit 0' TERM; echo ok >/tmp/index.html; httpd -p 127.0.0.1:5432 -h /tmp; sleep 2; killall httpd; httpd -f -p 5432 -h /tmp & wait"]
`
}

const declares5432 = "ports: [{containerPort: 5432}, {containerPort: 9, protocol: UDP}]"

// exposing is an image that says it serves these ports.
func (w *world) exposing(ports string) string {
	w.t.Helper()
	w.write(".crate/Exposing", "FROM "+busyboxImage+"\nEXPOSE "+ports+"\n")
	w.podmanOK("build", "-q", "-t", w.devImage()+":exposing", "-f", w.root+"/.crate/Exposing")
	w.t.Cleanup(func() { _, _ = w.podman("image", "rm", w.devImage()+":exposing") })
	return w.devImage() + ":exposing"
}

const askOnce = "wget -T 2 -qO- http://postgres:5432/"

func TestAServiceIsThereForSetupAndTheCommand(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{system.Work, system.Check} {
		for _, from := range []string{"definition", "image"} {
			t.Run(kind+" the port by "+from, func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, worldOpts{Kind: kind, Services: true, Setup: askOnce + " >node_modules/asked", Router: noRouter{}})
				image, ports := busyboxImage, declares5432
				if from == "image" {
					image, ports = w.exposing("5432/tcp 9/udp"), ""
				}
				w.write(".crate/pod.yaml", slowService(image, ports))
				w.up()
				if got := w.mustRun("sh", "-c", askOnce+"; cat node_modules/asked"); got != "ok\nok\n" {
					t.Errorf("the command and setup got %q", got)
				}
				if kind == system.Check {
					w.over()
				} else {
					w.podmanOK("pod", "stop", "-t", "0", w.name+"-postgres") // and once it is started again
					w.up()
					w.mustRun("sh", "-c", askOnce)
					w.down()
				}
			})
		}
	}
}

// A port that nothing serves holds nobody back for longer than the limit, and is said once. A service with no port is not
// waited for, and that is said once too. CRATE_LIMIT_SCALE is the process's, so this runs alone.
func TestAServiceThatDoesNotListenHoldsNobodyBack(t *testing.T) {
	t.Setenv("CRATE_LIMIT_SCALE", "6")
	for _, c := range []struct {
		name, ports, says string
		waits             bool
	}{
		{"a port that its image exposes and nothing serves", "5432 7777", "the service postgres does not listen on port 7777 after 10s", true},
		{"no port", "", "nothing waits for the service postgres", false},
	} {
		w := newWorld(t, worldOpts{Kind: system.Work, Services: true, Router: noRouter{}})
		image := busyboxImage
		if c.ports != "" {
			image = w.exposing(c.ports)
		}
		w.write(".crate/pod.yaml", slowService(image, ""))
		began := time.Now()
		w.up()
		if took := time.Since(began); took > 25*time.Second || (took > 10*time.Second) != c.waits {
			t.Errorf("%s: up took %s", c.name, took)
		}
		if strings.Count(w.out.String(), c.says) != 1 {
			t.Errorf("%s: expected %q once in\n%s", c.name, c.says, w.out.String())
		}
		w.up()
		if err := w.level(true); err != nil || strings.Count(w.out.String(), c.says) != 1 {
			t.Errorf("%s: a second up and a run, %v:\n%s", c.name, err, w.out.String())
		}
		w.down()
	}
}
