package devimage

import (
	"context"
	"io"
	"strings"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/ship"
)

// The cache: a dev image is addressed by the hash of its inputs, so the registry's copy is the same image on every
// machine. The server's merge queue is its one writer: each image a check makes there is pushed at once by its hash
// (Push), and each green main's is pushed again as <image>:main (Point), the image Ref falls back to. Every other
// machine only reads: Local pulls by hash, and builds only an image no check has made yet. The writes need podman
// alone.

// Of is the dev image's name and the hash of its inputs at o.Rev. o.Root may be a bare repo.
func Of(o Options) (image, hash string, err error) {
	p, hash, err := openAtHash(o)
	if err != nil {
		return "", "", err
	}
	return p.image, hash, nil
}

// Held is the hash of each of image's tags that this machine's store holds and Local put there (the ledger). It asks
// the store about each one by name (podman image exists) and never lists it: a listing waits for any write to the
// store, a prune or a build's commit, past its limit (ledger.go). A tag the store no longer holds leaves the ledger.
func Held(ctx context.Context, image string) ([]string, error) {
	ctx = process.EnsureBudget(ctx, limit.Busy()) // one budget of waiting for a busy store for all the asks
	var hashes []string
	for _, hash := range noted(image) {
		tag := image + ":" + hash
		held, err := InStore(ctx, tag)
		if err != nil {
			return nil, err
		}
		if !held {
			if err := forget(tag); err != nil {
				return nil, err
			}
			continue
		}
		hashes = append(hashes, hash)
	}
	return hashes, nil
}

// Push sends this machine's <image>:<hash> to the registry, logged in by authfile. It builds nothing: the image is the
// one a check made here. A push of what the registry holds sends only its manifest again, so no ask comes first.
func Push(image, hash, authfile string, stderr io.Writer) error {
	return push(image+":"+hash, image+":"+hash, authfile, stderr)
}

// Point sends this machine's <image>:<hash> to the registry as <image>:main, logged in by authfile.
func Point(image, hash, authfile string, stderr io.Writer) error {
	return push(image+":"+hash, image+":main", authfile, stderr)
}

func push(local, dest, authfile string, stderr io.Writer) error {
	args := append([]string{"push", "--quiet"}, registryFlags(dest, authfile)...)
	return run(context.Background(), call{name: "podman push", limit: limit.Push(), prog: "podman", args: append(args, local, dest)}, stderr, stderr)
}

// registryFlags are the flags podman and skopeo take for ref's registry: the login, when one is given, and plain HTTP
// for a registry on this machine.
func registryFlags(ref, authfile string) []string {
	var flags []string
	if authfile != "" {
		flags = append(flags, "--authfile", authfile)
	}
	if ship.Plain(ref) {
		flags = append(flags, "--tls-verify=false")
	}
	return flags
}

// cutTag parts a ref into its repository and its tag at the last colon, so a registry's port stays in the repository.
func cutTag(ref string) (repo, tag string, ok bool) {
	i := strings.LastIndex(ref, ":")
	if i < 0 || strings.Contains(ref[i:], "/") {
		return ref, "", false
	}
	return ref[:i], ref[i+1:], true
}
