// Package secrets keeps the values crate itself holds as secrets out of the files it writes. crate holds three kinds: the
// GitHub App's key and the installation tokens it makes, and the push login (the registry's write token). No check,
// postsubmit or workspace is given any of them, and no crate step prints one. This package is the second line
// anyway: each file of a run's output, and each change's log, is written through Mask, which replaces every value crate
// knows with ***, so a value that reached a log by any path (a tool's error that echoes its input, a verbose
// call) never reaches its file. What a repo's own check prints is the repo's, and crate masks only the values it knows.
package secrets

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/matta-kelly/crate/internal/github"
	"github.com/matta-kelly/crate/internal/ship"
)

// Replacement is what a secret becomes in a log.
const Replacement = "***"

// minLen is the shortest value masked: a shorter one is a word, not a secret, and would cut a log to pieces.
const minLen = 8

var (
	mu sync.Mutex
	// held are the values given to Hold, each counted: a value held twice is held until both release it
	held = map[string]int{}
	// the values of the files, read at most once in refresh
	cached  []string
	readAt  time.Time
	readKey string // where they were read from
	refresh = time.Second
)

// Hold says values are secrets for as long as the run that has them lasts: the Secrets crate renders into a check, a
// postsubmit or a workspace are read from the repo's own files, where crate reads them to mount them, and held here
// in memory, never written anywhere new. release lets them go; call it once, when the system comes down.
func Hold(values ...string) (release func()) {
	var mine []string
	mu.Lock()
	for _, v := range values {
		if v = strings.TrimSpace(v); len(v) >= minLen {
			held[v]++
			mine = append(mine, v)
		}
	}
	cached = nil
	mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			defer mu.Unlock()
			for _, v := range mine {
				if held[v]--; held[v] <= 0 {
					delete(held, v)
				}
			}
			cached = nil
		})
	}
}

// Values are the secrets crate holds, longest first, as its own files hold them: the App's key, the installation tokens
// it cached (a token is cached as it is made, before any call uses it), and the push login.
func Values() []string {
	mu.Lock()
	defer mu.Unlock()
	key := github.Dir() + "|" + os.Getenv("XDG_RUNTIME_DIR")
	if cached != nil && key == readKey && time.Since(readAt) < refresh {
		return cached
	}
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) >= minLen && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for v := range held {
		add(v)
	}
	if raw, err := os.ReadFile(filepath.Join(github.Dir(), "github-app.pem")); err == nil {
		var body []string
		for _, line := range strings.Split(string(raw), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "-----") {
				add(line)
				body = append(body, line)
			}
		}
		add(strings.Join(body, ""))
	}
	for _, file := range github.TokenFiles() {
		if raw, err := os.ReadFile(file); err == nil {
			var tok struct {
				Token string `json:"token"`
			}
			if json.Unmarshal(raw, &tok) == nil {
				add(tok.Token)
			}
		}
	}
	if raw, err := os.ReadFile(ship.AuthFile()); err == nil {
		var auths struct {
			Auths map[string]map[string]any `json:"auths"`
		}
		if json.Unmarshal(raw, &auths) == nil {
			for _, entry := range auths.Auths {
				for _, key := range []string{"auth", "password", "identitytoken", "registrytoken"} {
					v, _ := entry[key].(string)
					add(v)
					if key == "auth" {
						if dec, err := base64.StdEncoding.DecodeString(v); err == nil {
							add(string(dec))
							if _, pass, ok := strings.Cut(string(dec), ":"); ok {
								add(pass)
							}
						}
					}
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	cached, readAt, readKey = out, time.Now(), key
	if cached == nil {
		cached = []string{}
	}
	return cached
}

// MaskString is text with each secret replaced.
func MaskString(text string) string {
	for _, v := range Values() {
		text = strings.ReplaceAll(text, v, Replacement)
	}
	return text
}

// Writer masks what is written to it before it goes on to w. A secret that falls across two writes is still found: the
// end of a write that begins a secret waits for the next write, and Close sends it. Nothing else waits, so a log that is
// read while it is written is whole.
type Writer struct {
	w    io.Writer
	mu   sync.Mutex
	tail []byte
}

// Mask is w, written through the mask. Close it to send what it still holds.
func Mask(w io.Writer) *Writer { return &Writer{w: w} }

// Write masks p and passes it on. It reports all of p written.
func (m *Writer) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data := append(m.tail, p...)
	values := Values()
	for _, v := range values {
		data = bytes.ReplaceAll(data, []byte(v), []byte(Replacement))
	}
	hold := 0 // only the end of data that begins a secret waits for the rest of it: a log read as it is written is whole
	for _, v := range values {
		for k := min(len(v)-1, len(data)); k > hold; k-- {
			if bytes.HasSuffix(data, []byte(v[:k])) {
				hold = k
				break
			}
		}
	}
	m.tail = append([]byte(nil), data[len(data)-hold:]...)
	if _, err := m.w.Write(data[:len(data)-hold]); err != nil {
		return len(p), err
	}
	return len(p), nil
}

// Close sends what the writer still holds, and does not close w.
func (m *Writer) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.tail) == 0 {
		return nil
	}
	data := m.tail
	m.tail = nil
	for _, v := range Values() {
		data = bytes.ReplaceAll(data, []byte(v), []byte(Replacement))
	}
	_, err := m.w.Write(data)
	return err
}
