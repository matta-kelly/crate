// Package githubtest stands in for GitHub in a test: the App's login in a config folder of the test's own, and an API
// that answers the App's calls (a repo's installation, a token for it) and hands every other call to the test.
package githubtest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Installation is the id the stand-in gives every repo's installation, and Token the token it makes for it.
const (
	Installation = "42"
	Token        = "ghs_test"
)

// API is the stand-in: Key is the App's key, Tokens counts the tokens it made.
type API struct {
	URL    string
	Key    *rsa.PrivateKey
	Tokens atomic.Int32
}

// Login writes the App's login (github-app-id 7, and a new key) to a config folder of the test's own, and returns the
// key. A test that wants no login calls only t.Setenv("XDG_CONFIG_HOME", t.TempDir()).
func Login(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	dir := filepath.Join(config, "crate")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(filepath.Join(dir, "github-app.pem"), pemKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "github-app-id"), []byte("7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	return key
}

// Serve is the App's login (Login) and the stand-in API, set as CRATE_GITHUB_API. It answers the App's calls when
// they carry a JWT, and passes every other call to rest, which a call with the token must reach.
func Serve(t *testing.T, rest http.Handler) *API {
	t.Helper()
	a := &API{Key: Login(t)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation") && strings.Count(auth, ".") == 2:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/"+Installation+"/access_tokens" &&
			strings.Count(auth, ".") == 2:
			a.Tokens.Add(1)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": Token, "expires_at": time.Now().Add(time.Hour)})
		case auth == "Bearer "+Token && rest != nil:
			rest.ServeHTTP(w, r)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	a.URL = srv.URL
	t.Setenv("CRATE_GITHUB_API", srv.URL)
	return a
}
