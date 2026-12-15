package system

// In a workspace the dev server runs the change's code in the dev image, so a definition may not reach for the host: it
// is refused, and nothing is stripped. A check and a postsubmit run the definition as production does, so they refuse
// none of it.

import (
	"strings"
	"testing"
)

func podWith(extraSpec, extraMeta string) string {
	return "apiVersion: v1\nkind: Pod\nmetadata:\n  name: hello\n" + extraMeta + "spec:\n" + extraSpec +
		"  containers:\n    - name: web\n      image: example.test/hello:VERSION\n      command: [\"true\"]\n"
}

func TestAWorkspaceRefusesWhatLetsTheDevServerReachTheHost(t *testing.T) {
	dev := &Dev{Image: "dev:1", Checkout: "/r", Command: "true"}
	for _, row := range []struct{ name, spec, meta, refuses string }{
		{"hostNetwork", "  hostNetwork: true\n", "", "hostNetwork"},
		{"hostPID", "  hostPID: true\n", "", "hostPID"},
		{"hostIPC", "  hostIPC: true\n", "", "hostIPC"},
		{"shareProcessNamespace", "  shareProcessNamespace: true\n", "", "shareProcessNamespace"},
		{"hostUsers", "  hostUsers: false\n", "", "hostUsers"},
		{"the Pod's securityContext", "  securityContext:\n    sysctls:\n      - { name: net.ipv4.ip_forward, value: \"1\" }\n", "", "securityContext"},
		{"a hostPath volume", "  volumes:\n    - name: sock\n      hostPath: { path: /run/user/1000/podman/podman.sock }\n", "", "hostPath volume sock"},
		{"a Kubernetes seccomp annotation on the Pod", "", "  annotations:\n    seccomp.security.alpha.kubernetes.io/pod: unconfined\n", "seccomp.security.alpha.kubernetes.io/pod"},
		{"a Kubernetes seccomp annotation on a container", "", "  annotations:\n    container.seccomp.security.alpha.kubernetes.io/web: unconfined\n", "container.seccomp.security.alpha.kubernetes.io/web"},
		{"an annotation nobody allowed", "", "  annotations:\n    example.test/anything: x\n", "example.test/anything"},
		{"a seccomp annotation", "", "  annotations:\n    io.podman.annotations.seccomp/container/web: unconfined\n", "io.podman.annotations.seccomp/container/web"},
		{"a privileged annotation", "", "  annotations:\n    io.podman.annotations.privileged/web: \"true\"\n", "io.podman.annotations.privileged/web"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := render([]byte(podWith(row.spec, row.meta)), nil, "sys", "hello", "img", dev)
			if err == nil || !strings.Contains(err.Error(), row.refuses) {
				t.Errorf("expected the workspace to refuse %s, got %v", row.refuses, err)
			}
			if _, err := render([]byte(podWith(row.spec, row.meta)), nil, "sys", "hello", "img", nil); err != nil {
				t.Errorf("expected a check, which runs the definition as production does, to refuse nothing, got %v", err)
			}
		})
	}
}

// What the repos use stays: the sdnotify annotation, a false host setting, and a plain definition.
func TestAWorkspaceKeepsWhatTheReposDefinitionsUse(t *testing.T) {
	dev := &Dev{Image: "dev:1", Checkout: "/r", Command: "true"}
	for name, text := range map[string]string{
		"the sdnotify annotation": podWith("", "  annotations:\n    io.containers.sdnotify: healthy\n"),
		"false host settings":     podWith("  hostNetwork: false\n  hostPID: false\n", ""),
		"a plain Pod":             podWith("", ""),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := render([]byte(text), nil, "sys", "hello", "img", dev); err != nil {
				t.Errorf("expected it kept, got %v", err)
			}
		})
	}
}

func TestAWorkspaceRefusesAHostPortAndKeepsAContainerPort(t *testing.T) {
	dev := &Dev{Image: "dev:1", Checkout: "/r", Command: "true"}
	pod := func(port string) []byte {
		return []byte("apiVersion: v1\nkind: Pod\nmetadata:\n  name: hello\nspec:\n  containers:\n    - name: web\n      image: example.test/hello:VERSION\n      command: [\"true\"]\n      ports:\n        - " + port + "\n")
	}
	if _, err := render(pod("{ name: web, containerPort: 8080, hostPort: 80 }"), nil, "sys", "hello", "img", dev); err == nil || !strings.Contains(err.Error(), "hostPort") {
		t.Errorf("expected the workspace to refuse a hostPort, got %v", err)
	}
	if _, err := render(pod("{ name: web, containerPort: 8080 }"), nil, "sys", "hello", "img", dev); err != nil {
		t.Errorf("expected a containerPort kept, got %v", err)
	}
}

const ownSecret = "apiVersion: v1\nkind: Secret\nmetadata:\n  name: mine\nstringData:\n  WORD: w\n"

func foreignPod(volumes, container string) []byte {
	return []byte("apiVersion: v1\nkind: Pod\nmetadata:\n  name: hello\nspec:\n" + volumes +
		"  containers:\n    - name: web\n      image: example.test/hello:VERSION\n      command: [\"true\"]\n" + container)
}

func TestAWorkspaceRefusesAnImagePullSecretAndADeviceInTheResources(t *testing.T) {
	dev := &Dev{Image: "dev:1", Checkout: "/r", Command: "true"}
	for _, row := range []struct{ name, volumes, container, refuses string }{
		{"an image pull secret", "  imagePullSecrets:\n    - name: mine\n", "", "imagePullSecrets"},
		{"a device in the limits", "", "      resources:\n        limits: { example.com/dev=all: \"1\" }\n", "example.com/dev=all"},
		{"a device in the requests", "", "      resources:\n        requests: { nvidia.com/gpu: \"1\" }\n", "nvidia.com/gpu"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := render(foreignPod(row.volumes, row.container), []byte(ownSecret), "sys", "hello", "img", dev)
			if err == nil || !strings.Contains(err.Error(), row.refuses) {
				t.Errorf("expected the workspace to refuse %s, got %v", row.refuses, err)
			}
			if _, err := render(foreignPod(row.volumes, row.container), []byte(ownSecret), "sys", "hello", "img", nil); err != nil {
				t.Errorf("expected a check to refuse nothing, got %v", err)
			}
		})
	}
}

// In a workspace what a definition names of volumes and secrets is the account's own, as in production and as before: the
// names pass through as they are, shared by the repo's workspaces.
func TestAWorkspaceKeepsTheNamesOfTheDefinitionsClaimsAndSecrets(t *testing.T) {
	dev := &Dev{Image: "dev:1", Checkout: "/r", Command: "true"}
	text := foreignPod("  volumes:\n    - name: v\n      persistentVolumeClaim: { claimName: board-data }\n    - name: s\n      secret: { secretName: the-accounts }\n",
		"      env:\n        - { name: W, valueFrom: { secretKeyRef: { name: the-accounts, key: K } } }\n")
	got, err := render(text, nil, "sys", "hello", "img", dev)
	if err != nil {
		t.Fatalf("expected the names passed through, got %v", err)
	}
	for _, want := range []string{"claimName: board-data", "secretName: the-accounts", "name: the-accounts,"} {
		if !strings.Contains(got.Document, want) {
			t.Errorf("expected %q as it is, got\n%s", want, got.Document)
		}
	}
}
