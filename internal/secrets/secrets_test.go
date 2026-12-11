package secrets_test

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matta-kelly/crate/internal/secrets"
)

// the values the test files hold, each long enough to be a secret
const (
	appKeyLine = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7known"
	token      = "ghs_16C7e42F292c6912E7710c838347Ae178B4a"
	registry   = "registry-write-token-0123456789"
)

// given puts the App's key, a cached installation token and the push login where crate keeps them.
func given(t *testing.T) {
	t.Helper()
	config, runtime := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	must(t, os.MkdirAll(filepath.Join(config, "crate"), 0o700))
	must(t, os.MkdirAll(filepath.Join(runtime, "crate"), 0o700))
	must(t, os.WriteFile(filepath.Join(config, "crate", "github-app.pem"), []byte("-----BEGIN RSA PRIVATE KEY-----\n"+appKeyLine+"\n-----END RSA PRIVATE KEY-----\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(runtime, "crate", "github-token-7.json"), []byte(`{"token":"`+token+`","expires_at":"2099-01-01T00:00:00Z"}`), 0o600))
	auth := base64.StdEncoding.EncodeToString([]byte("user:" + registry))
	must(t, os.WriteFile(filepath.Join(config, "crate", "push-auth.json"), []byte(`{"auths":{"ghcr.io":{"auth":"`+auth+`"}}}`), 0o600))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Every value crate holds as a secret is masked in a text: the App's key, a cached token, and the push login (its
// encoded form, and the password in it).
func TestEachSecretCrateHoldsIsMasked(t *testing.T) {
	given(t)
	for name, value := range map[string]string{
		"the App's key": appKeyLine, "an installation token": token, "the push login's password": registry,
		"the push login's auth": base64.StdEncoding.EncodeToString([]byte("user:" + registry)),
	} {
		got := secrets.MaskString("before " + value + " after")
		if strings.Contains(got, value) || got != "before *** after" {
			t.Errorf("%s: expected it masked, got %q", name, got)
		}
	}
	if got := secrets.MaskString("nothing to hide here"); got != "nothing to hide here" {
		t.Errorf("expected a text with no secret as it is, got %q", got)
	}
}

// A writer masks a secret whole, across two writes, and at the end: nothing of it reaches the file.
func TestAWriterMasksASecretThatFallsAcrossTwoWrites(t *testing.T) {
	given(t)
	var out bytes.Buffer
	w := secrets.Mask(&out)
	half := len(token) / 2
	for _, chunk := range []string{"push said: ", token[:half], token[half:], " and so on", "\nthe end " + registry[:5], registry[5:]} {
		if _, err := w.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	must(t, w.Close())
	if strings.Contains(out.String(), token) || strings.Contains(out.String(), registry) {
		t.Errorf("expected no secret in the output, got %q", out.String())
	}
	if want := "push said: *** and so on\nthe end ***"; out.String() != want {
		t.Errorf("expected %q, got %q", want, out.String())
	}
}

// A value held for a run is masked while it is held, by as many holders as hold it, and not after the last lets go.
func TestAHeldValueIsMaskedUntilItsLastHolderLetsGo(t *testing.T) {
	given(t)
	value := "a-mounted-secret-value"
	first, second := secrets.Hold(value), secrets.Hold(value, "short")
	if got := secrets.MaskString("it is " + value + " and short"); got != "it is *** and short" {
		t.Errorf("expected the held value masked and a short word left, got %q", got)
	}
	first()
	first() // a second release of the same holder changes nothing
	if got := secrets.MaskString(value); got != "***" {
		t.Errorf("expected it still masked for the second holder, got %q", got)
	}
	second()
	if got := secrets.MaskString(value); got != value {
		t.Errorf("expected it let go with the last holder, got %q", got)
	}
}

// Only the end of a write that begins a secret waits: any other text is in the file at once, so a log that is read as it
// is written (a failed run's last lines go into a revert's message) is whole.
func TestAWriterHoldsNothingBackThatIsNotTheStartOfASecret(t *testing.T) {
	given(t)
	var out bytes.Buffer
	w := secrets.Mask(&out)
	_, _ = w.Write([]byte("the last lines of the failure\n"))
	if got := out.String(); got != "the last lines of the failure\n" {
		t.Errorf("expected all of it written at once, got %q", got)
	}
	_, _ = w.Write([]byte("then " + token[:6]))
	if got := out.String(); got != "the last lines of the failure\nthen " {
		t.Errorf("expected only the start of the token to wait, got %q", got)
	}
	_, _ = w.Write([]byte("zzz"))
	must(t, w.Close())
	if got := out.String(); got != "the last lines of the failure\nthen "+token[:6]+"zzz" {
		t.Errorf("expected what only began a secret written once it was not one, got %q", got)
	}
}
