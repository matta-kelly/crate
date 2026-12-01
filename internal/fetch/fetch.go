// Package fetch puts what a check reads from a private registry into an OCI image layout, before the check runs, with
// the account's own registry login. The check reads the layout and holds no credential: code in a change never sees
// the login. Each item is a source and its digest: an OCI repository, fetched by the digest with all it refers to, or
// an https URL, a file proved by its digest. Each is kept in the layout by its digest, so a second fetch of it is no
// download.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content/oci"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// Path is where the tools member reads the layout, which CRATE_FETCHED names.
const Path = "/run/crate/fetched"

// Item is one thing to fetch: its source, an OCI repository or an https URL, and its digest.
type Item struct {
	Source string
	Digest string
}

func (i Item) url() bool {
	return strings.HasPrefix(i.Source, "https://") || strings.HasPrefix(i.Source, "http://")
}

var sha256Digest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Parse reads the fetch command's output: one item a line, its source and its digest, apart by space. A blank line is
// skipped; any other line that is not two fields, or whose digest is not sha256:<64 hex>, is an error that names it.
// The same item twice is one.
func Parse(out string) ([]Item, error) {
	var items []Item
	seen := map[Item]bool{}
	for n, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || !sha256Digest.MatchString(fields[1]) {
			return nil, fmt.Errorf("[tools] fetch: line %d, %q: expected a source and its digest, sha256:<64 hex>", n+1, line)
		}
		item := Item{Source: fields[0], Digest: fields[1]}
		if !seen[item] {
			seen[item] = true
			items = append(items, item)
		}
	}
	return items, nil
}

// Fetcher fetches into one layout. Login is the account's registry login file, "" for none; HTTP is the client for a
// URL, a five-minute limit when nil; Plain says a registry is reached over plain HTTP (this machine's own).
type Fetcher struct {
	Layout string
	Login  string
	HTTP   *http.Client
	Plain  func(source string) bool
}

// Fetch puts each item in the layout, proved by its digest. A blob the layout holds is not fetched again.
func (f Fetcher) Fetch(ctx context.Context, items []Item) error {
	store, err := oci.New(f.Layout)
	if err != nil {
		return fmt.Errorf("fetch: the layout %s: %w", f.Layout, err)
	}
	for _, item := range items {
		if item.url() {
			err = f.file(ctx, store, item)
		} else {
			// the copy of the graph skips each blob the layout holds, so a fetch that stopped is finished
			err = f.artifact(ctx, store, item)
		}
		if err != nil {
			return fmt.Errorf("fetch %s %s: %w", item.Source, item.Digest, err)
		}
	}
	return nil
}

// artifact copies the manifest of item's digest from its repository, with every blob it refers to.
func (f Fetcher) artifact(ctx context.Context, store *oci.Store, item Item) error {
	repo, err := remote.NewRepository(item.Source)
	if err != nil {
		return err
	}
	if f.Plain != nil {
		repo.PlainHTTP = f.Plain(item.Source)
	}
	client := &auth.Client{Client: retry.DefaultClient, Cache: auth.NewCache()}
	if f.Login != "" {
		creds, err := credentials.NewFileStore(f.Login)
		if err != nil {
			return fmt.Errorf("the registry login %s: %w", f.Login, err)
		}
		client.Credential = credentials.Credential(creds)
	}
	repo.Client = client
	desc, err := repo.Resolve(ctx, item.Digest)
	if err != nil {
		return err
	}
	if desc.Digest.String() != item.Digest {
		return fmt.Errorf("the registry gave %s", desc.Digest)
	}
	return oras.CopyGraph(ctx, repo, store, desc, oras.DefaultCopyGraphOptions)
}

// file downloads item's URL and keeps it by its digest. The store proves the body against the digest.
func (f Fetcher) file(ctx context.Context, store *oci.Store, item Item) error {
	desc := ocispec.Descriptor{MediaType: "application/octet-stream", Digest: digest.Digest(item.Digest)}
	if held, err := store.Exists(ctx, desc); err != nil || held {
		return err
	}
	client := f.HTTP
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, item.Source, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET: %s", resp.Status)
	}
	tmp, err := os.CreateTemp(f.Layout, ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	size, err := io.Copy(tmp, resp.Body)
	if err != nil {
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	desc.Size = size
	if err := store.Push(ctx, desc, tmp); err != nil {
		return fmt.Errorf("its body is not %s: %w", item.Digest, err)
	}
	return nil
}

// LoginFile is the account's registry login where podman keeps it (containers-auth.json(5)): REGISTRY_AUTH_FILE, else
// ${XDG_RUNTIME_DIR}/containers/auth.json, else ${XDG_CONFIG_HOME:-~/.config}/containers/auth.json. None is "".
func LoginFile() (string, error) {
	if file := os.Getenv("REGISTRY_AUTH_FILE"); file != "" {
		if _, err := os.Stat(file); err != nil {
			return "", fmt.Errorf("REGISTRY_AUTH_FILE: %w", err)
		}
		return file, nil
	}
	var places []string
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		places = append(places, filepath.Join(dir, "containers", "auth.json"))
	}
	config := os.Getenv("XDG_CONFIG_HOME")
	if config == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		config = filepath.Join(home, ".config")
	}
	places = append(places, filepath.Join(config, "containers", "auth.json"))
	for _, place := range places {
		_, err := os.Stat(place)
		if err == nil {
			return place, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}
