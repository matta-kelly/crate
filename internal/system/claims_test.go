package system

// A claim is the workspace's own: render names each persistentVolumeClaim's volume for the system, in a check and in a
// workspace, so two workspaces of a repo never share one. Production plays the definition as it is, and keeps the name.

import (
	"slices"
	"strings"
	"testing"
)

const claiming = `apiVersion: v1
kind: Pod
metadata:
  name: keep
spec:
  containers:
    - name: keep
      image: example.test/keep:VERSION
      volumeMounts:
        - { name: data, mountPath: /data }
        - { name: logs, mountPath: /logs }
        - { name: cache, mountPath: /cache }
        - { name: word, mountPath: /run/keep }
  volumes:
    - name: data
      persistentVolumeClaim: { claimName: keep-data }
    - name: logs
      persistentVolumeClaim: { claimName: keep-logs, readOnly: true }
    - name: cache
      emptyDir: {}
    - name: word
      secret: { secretName: keep }
`

const claimingValues = "apiVersion: v1\nkind: Secret\nmetadata:\n  name: keep\nstringData:\n  WORD: w\n"

func TestAClaimIsTheSystemsOwnVolume(t *testing.T) {
	for _, row := range []struct {
		kind string
		dev  *Dev
	}{{"a check", nil}, {"a workspace", &Dev{Image: "dev:1", Checkout: "/c", Command: "serve"}}} {
		r, err := render([]byte(claiming), []byte(claimingValues), "board-x", "keep", "localhost/keep", row.dev)
		if err != nil {
			t.Fatalf("%s: %v", row.kind, err)
		}
		if want := []string{"board-x.keep-data", "board-x.keep-logs"}; !slices.Equal(r.Claims, want) {
			t.Errorf("%s: the claims are %q, expected %q", row.kind, r.Claims, want)
		}
		for _, want := range []string{"claimName: board-x.keep-data", "claimName: board-x.keep-logs", "name: board-x-cache", "secretName: board-x.keep.keep"} {
			if !strings.Contains(r.Document, want) {
				t.Errorf("%s: the play does not hold %q:\n%s", row.kind, want, r.Document)
			}
		}
		if strings.Contains(r.Document, "claimName: keep-data") {
			t.Errorf("%s: the play still claims the account's own volume:\n%s", row.kind, r.Document)
		}
	}
}

func TestAClaimWithADotIsRefused(t *testing.T) {
	_, err := render([]byte(strings.Replace(claiming, "claimName: keep-data", "claimName: keep.data", 1)), []byte(claimingValues), "board-x", "keep", "localhost/keep", nil)
	if err == nil || !strings.Contains(err.Error(), "keep.data") || !strings.Contains(err.Error(), "dot") {
		t.Errorf("a claim with a dot: expected a refusal that names it and the dot, got %v", err)
	}
}
