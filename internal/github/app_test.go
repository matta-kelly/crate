package github_test

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/matta-kelly/crate/internal/github"
	"github.com/matta-kelly/crate/internal/github/githubtest"
)

// The token for a repo is its installation's, made with a JWT the App's key signed, for the App's id.
func TestTokenIsTheInstallations(t *testing.T) {
	key := githubtest.Login(t)
	var jwt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwt = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch r.URL.Path {
		case "/repos/owner/name/installation":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9})
		case "/app/installations/9/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_x", "expires_at": time.Now().Add(time.Hour)})
		default:
			http.Error(w, r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv(github.APIEnv, srv.URL)

	got, err := github.Token(context.Background(), "owner/name")
	if err != nil || got != "ghs_x" {
		t.Fatalf("Token = %q, %v", got, err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("the call's JWT: %q", jwt)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Errorf("the JWT is not signed by the App's key: %v", err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	_ = json.Unmarshal(raw, &claims)
	if claims.Iss != "7" || claims.Exp-claims.Iat > 600 || claims.Iat > time.Now().Unix() {
		t.Errorf("claims %+v: want iss 7, issued in the past, for 10 minutes or less", claims)
	}
}

// A token made before is used again while it has time left, so a burst of git calls makes one.
func TestTokenIsKept(t *testing.T) {
	api := githubtest.Serve(t, nil)
	for range 3 {
		if got, err := github.Token(context.Background(), "owner/name"); err != nil || got != githubtest.Token {
			t.Fatalf("Token = %q, %v", got, err)
		}
	}
	if n := api.Tokens.Load(); n != 1 {
		t.Errorf("tokens made: %d, want 1", n)
	}
}

func TestNoApp(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, err := github.Token(context.Background(), "owner/name"); !errors.Is(err, github.ErrNoApp) {
		t.Errorf("no login: %v", err)
	}
	if github.HasApp() {
		t.Error("HasApp with no login")
	}
}

// git's credential helper: a get for github.com/<owner>/<name> gets the token; another host, or a store, gets nothing.
func TestCredential(t *testing.T) {
	githubtest.Serve(t, nil)
	var out strings.Builder
	in := "protocol=https\nhost=github.com\npath=owner/name.git\n\n"
	if err := github.Credential(context.Background(), "get", strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if want := "username=x-access-token\npassword=" + githubtest.Token + "\n"; out.String() != want {
		t.Errorf("get: %q, want %q", out.String(), want)
	}
	for op, in := range map[string]string{
		"get":   "protocol=https\nhost=gitlab.com\npath=owner/name.git\n",
		"store": "protocol=https\nhost=github.com\npath=owner/name.git\nusername=x\npassword=y\n",
	} {
		out.Reset()
		if err := github.Credential(context.Background(), op, strings.NewReader(in), &out); err != nil || out.Len() != 0 {
			t.Errorf("%s %q: %q, %v; want nothing", op, in, out.String(), err)
		}
	}
	out.Reset()
	if err := github.Credential(context.Background(), "get", strings.NewReader("protocol=https\nhost=github.com\n"), &out); err == nil {
		t.Error("a get with no path is refused, so useHttpPath is set")
	}
}
