package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A repo whose copy is on GitHub over https logs in through crate github-login, by the repo's path, and a deploy key
// made for it before goes: its core.sshCommand and its key files.
func TestInitGitHubLogsInAsTheApp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	bare := filepath.Join(t.TempDir(), "name.git")
	if o, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", bare).CombinedOutput(); err != nil {
		t.Fatal(string(o))
	}
	key := filepath.Join(home, ".ssh", "crate-name")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{key, key + ".pub"} {
		if err := os.WriteFile(f, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if o, err := exec.Command("git", "-C", bare, "config", "core.sshCommand", "ssh -i "+key).CombinedOutput(); err != nil {
		t.Fatal(string(o))
	}

	var out strings.Builder
	if err := initRepo(bare, "https://github.com/owner/name.git", &out, false); err != nil {
		t.Fatal(err)
	}
	get := func(k string) string {
		o, _ := exec.Command("git", "-C", bare, "config", "--get", k).Output()
		return strings.TrimSpace(string(o))
	}
	if h := get("credential.https://github.com.helper"); !strings.HasSuffix(h, "/bin/crate github-login") {
		t.Errorf("the helper: %q", h)
	}
	if get("credential.https://github.com.useHttpPath") != "true" {
		t.Error("useHttpPath is not set, so the helper cannot tell the repo")
	}
	if s := get("core.sshCommand"); s != "" {
		t.Errorf("the old key's sshCommand stays: %q", s)
	}
	for _, f := range []string{key, key + ".pub"} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s stays", f)
		}
	}
	if u := get("remote.github.url"); u != "https://github.com/owner/name.git" {
		t.Errorf("the remote: %q", u)
	}
}
