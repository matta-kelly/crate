package system_test

// A workspace's claim of the definition is a volume of the workspace's own, with the life of crate's own workspace volumes
// (the [tools] volumes): made by the up, kept while the workspace is up, and removed by the down. So a down and an up again
// leave neither the data of the claim nor the data of node_modules.

import (
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/system"
)

func TestAWorkspacesClaimHasTheLifeOfItsToolsVolumes(t *testing.T) {
	t.Parallel()
	app := strings.Replace(definition, "      volumeMounts:\n", "      volumeMounts:\n        - { name: data, mountPath: /data }\n", 1)
	app = strings.Replace(app, "  volumes:\n", "  volumes:\n    - name: data\n      persistentVolumeClaim: { claimName: hello-data }\n", 1)
	files := definedFiles(devValues)
	files["deploy/app.yaml"] = app
	w := newWorld(t, worldOpts{Kind: system.Work, Busybox: true, Apps: hello(`mkdir -p /tmp/www && echo hi >/tmp/www/index.html && exec httpd -f -p 8080 -h /tmp/www`), AppFiles: files})
	claim := w.name + "-hello-hello-data" // <system>-<app>-<claim>: the workspace's own, never the definition's name
	container := w.name + "-hello-web"

	w.up()
	if names := w.podmanOK("volume", "ls", "--format", "{{.Name}}"); !strings.Contains(names, claim+"\n") && !strings.HasSuffix(names, claim) {
		t.Fatalf("expected the workspace's own volume %s, got %q", claim, names)
	}
	if names := w.podmanOK("volume", "ls", "--format", "{{.Name}}"); strings.Contains(" "+strings.ReplaceAll(names, "\n", " ")+" ", " hello-data ") {
		t.Errorf("expected nothing made under the definition's own claim name, got %q", names)
	}
	w.podmanOK("exec", container, "sh", "-c", "echo claim > /data/marker")
	w.mustRun("sh", "-c", "echo tools > node_modules/marker")
	if got := strings.TrimSpace(w.podmanOK("exec", container, "cat", "/data/marker")); got != "claim" {
		t.Fatalf("the claim's data: expected it written, got %q", got)
	}

	// a second up changes nothing, and the data stays
	w.up()
	if got := strings.TrimSpace(w.podmanOK("exec", container, "cat", "/data/marker")); got != "claim" {
		t.Errorf("after a second up: expected the data kept, got %q", got)
	}

	// the down removes the workspace's volumes: the claim's with the tools member's, and nothing is left
	if err := w.sys.Remove(nil); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	w.mustLeaveNothing()
	if names := w.podmanOK("volume", "ls", "--format", "{{.Name}}"); strings.Contains(names, claim) || strings.Contains(names, w.name+"-node-modules") {
		t.Errorf("after the down: expected neither the claim's volume nor node_modules, got %q", names)
	}

	// and an up again finds neither marker: the claim has the life of the tools volume
	w.up()
	if out, err := w.podman("exec", container, "cat", "/data/marker"); err == nil {
		t.Errorf("after a down and an up: expected the claim's data gone, as the tools volume's is, got %q", out)
	}
	if r := w.run("cat", "node_modules/marker"); r.code == 0 {
		t.Errorf("after a down and an up: expected node_modules gone too, got %q", r.out)
	}
}
