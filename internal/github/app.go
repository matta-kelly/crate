// Package github is crate's one login to GitHub: a GitHub App, installed on the operator's account, whose key is on the
// server. It makes a token for a repo's installation, an hour long, which every call of crate's to GitHub sends: the
// copy of a green main and its tags, the intake's fetch, a new repo's seed, a commit status, and a version's release.
// So a repo needs no key of its own: the App's installation covers each repo on the account, a new one or a renamed one
// too.
package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/limit"
)

// ErrNoApp: the App's key or id is not on this machine, so crate has no login to GitHub.
var ErrNoApp = errors.New("no GitHub App login")

// APIEnv names GitHub's REST API, for a test that stands in for it; unset, it is GitHub's own.
const APIEnv = "CRATE_GITHUB_API"

// Dir is the folder of the App's login: $XDG_CONFIG_HOME/crate, ~/.config when it is unset. It holds github-app.pem,
// the App's private key, and github-app-id, its id. Only a call to GitHub reads them; no check, postsubmit or
// workspace mounts them.
func Dir() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = home + "/.config"
	}
	return filepath.Join(dir, "crate")
}

// HasApp says the App's login is on this machine: its id and key are in Dir.
func HasApp() bool {
	for _, f := range []string{"github-app-id", "github-app.pem"} {
		if _, err := os.Stat(filepath.Join(Dir(), f)); err != nil {
			return false
		}
	}
	return true
}

func api() string {
	if a := os.Getenv(APIEnv); a != "" {
		return a
	}
	return "https://api.github.com"
}

// Token is a token for repo (owner/name): its installation's, made with the App's key, or the one made before while it
// has 10 minutes or more left (a file in $XDG_RUNTIME_DIR/crate, mode 0600).
func Token(ctx context.Context, repo string) (string, error) {
	id, key, err := app()
	if err != nil {
		return "", err
	}
	jwt, err := sign(id, key, time.Now())
	if err != nil {
		return "", err
	}
	var inst struct {
		ID int64 `json:"id"`
	}
	if err := call(ctx, http.MethodGet, "/repos/"+repo+"/installation", jwt, http.StatusOK, &inst); err != nil {
		return "", fmt.Errorf("the App's installation on %s: %w", repo, err)
	}
	cache := cacheFile(inst.ID)
	if t, ok := cached(cache); ok {
		return t, nil
	}
	var tok struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := call(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(inst.ID, 10)+"/access_tokens", jwt,
		http.StatusCreated, &tok); err != nil {
		return "", fmt.Errorf("a token for %s: %w", repo, err)
	}
	if cache != "" {
		if raw, err := json.Marshal(tok); err == nil && os.MkdirAll(filepath.Dir(cache), 0o700) == nil {
			_ = os.WriteFile(cache, raw, 0o600)
		}
	}
	return tok.Token, nil
}

// app reads the App's id and key from Dir.
func app() (string, *rsa.PrivateKey, error) {
	rawID, err := os.ReadFile(filepath.Join(Dir(), "github-app-id"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, fmt.Errorf("%w: no %s", ErrNoApp, filepath.Join(Dir(), "github-app-id"))
	}
	if err != nil {
		return "", nil, err
	}
	rawKey, err := os.ReadFile(filepath.Join(Dir(), "github-app.pem"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, fmt.Errorf("%w: no %s", ErrNoApp, filepath.Join(Dir(), "github-app.pem"))
	}
	if err != nil {
		return "", nil, err
	}
	block, _ := pem.Decode(rawKey)
	if block == nil {
		return "", nil, fmt.Errorf("%s is no PEM key", filepath.Join(Dir(), "github-app.pem"))
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return strings.TrimSpace(string(rawID)), k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", nil, fmt.Errorf("the App's key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return "", nil, errors.New("the App's key is not RSA")
	}
	return strings.TrimSpace(string(rawID)), rk, nil
}

// sign is the App's JWT, as GitHub asks: RS256, issued a minute back for clock drift, for 9 minutes, by the App's id.
func sign(id string, key *rsa.PrivateKey, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": id})
	if err != nil {
		return "", err
	}
	body := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(body))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return body + "." + enc.EncodeToString(sig), nil
}

func cacheFile(installation int64) string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "crate", "github-token-"+strconv.FormatInt(installation, 10)+".json")
}

// TokenFiles are the files that hold the installation tokens crate cached: $XDG_RUNTIME_DIR/crate/github-token-*.json.
func TokenFiles() []string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(dir, "crate", "github-token-*.json"))
	return files
}

func cached(file string) (string, bool) {
	if file == "" {
		return "", false
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	var tok struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if json.Unmarshal(raw, &tok) != nil || tok.Token == "" || time.Until(tok.ExpiresAt) < 10*time.Minute {
		return "", false
	}
	return tok.Token, true
}

// call sends one request to GitHub's API with the App's JWT, and decodes the answer when its status is want.
func call(ctx context.Context, method, path, jwt string, want int, out any) error {
	ctx, cancel := context.WithTimeout(ctx, limit.GitHub())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, api()+path, bytes.NewReader(nil))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Credential answers git's credential helper protocol (gitcredentials(7)) for get: from the request git writes to in
// (protocol, host and path, as credential.useHttpPath gives), a username and password for an https call to
// github.com/<owner>/<name>. For another host, or another operation, it says nothing, so git asks the next helper.
func Credential(ctx context.Context, op string, in io.Reader, out io.Writer) error {
	raw, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	if op != "get" {
		return nil
	}
	req := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			req[k] = v
		}
	}
	if req["protocol"] != "https" || req["host"] != "github.com" {
		return nil
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(req["path"], "/"), ".git"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return fmt.Errorf("git asked for github.com with no owner/name path (%q): set credential.useHttpPath", req["path"])
	}
	token, err := Token(ctx, parts[0]+"/"+parts[1])
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "username=x-access-token\npassword=%s\n", token)
	return err
}
