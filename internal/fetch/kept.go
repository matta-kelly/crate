package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content/oci"
)

// keepAtMost is the size of the kept content, in bytes, above which it is emptied.
const keepAtMost = 1 << 30

// kept is what the fetches of this account keep for the next one, in one folder: the blobs, by digest, and a note for each
// item fetched, its descriptor. Content that a digest names never changes, so an item with a note needs no registry. The
// note is of the source and the digest together, so a pin that names the wrong source is still asked of that source. It
// holds no login and no URL.
//
// It is only a copy. What is not there, or is not its digest, is fetched as if nothing were kept, and what is wrong is
// emptied whole. Two fetches at once need no lock: a blob and a note each come into place whole, by a rename.
type kept struct {
	dir string // "" keeps nothing
	max int64
}

func (k kept) note(item Item) string {
	sum := sha256.Sum256([]byte(item.Source + " " + item.Digest))
	return filepath.Join(k.dir, "items", hex.EncodeToString(sum[:])+".json")
}

// give copies item with all it refers to into the layout, which proves each blob by its digest, and says if it did.
func (k kept) give(ctx context.Context, layout *oci.Store, item Item) bool {
	if k.dir == "" {
		return false
	}
	note, err := os.ReadFile(k.note(item))
	if err != nil {
		return false
	}
	var desc ocispec.Descriptor
	blobs, err := oci.NewStorage(k.dir)
	if err == nil {
		err = json.Unmarshal(note, &desc)
	}
	if err == nil && desc.Digest.String() == item.Digest {
		if err = oras.CopyGraph(ctx, blobs, layout, desc, oras.DefaultCopyGraphOptions); err == nil {
			return true
		}
	}
	if ctx.Err() == nil {
		_ = os.RemoveAll(k.dir)
	}
	return false
}

// keep copies item, as its source gave it, from the layout, and then writes its note, so an item with a note is whole. An
// empty desc is an item that no source was asked for: it has no note.
func (k kept) keep(ctx context.Context, layout *oci.Store, item Item, desc ocispec.Descriptor) error {
	if k.dir == "" || desc.Digest == "" {
		return nil
	}
	if k.size() > k.max {
		if err := os.RemoveAll(k.dir); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(k.dir, "items"), 0o700); err != nil {
		return err
	}
	blobs, err := oci.NewStorage(k.dir)
	if err != nil {
		return err
	}
	if err := oras.CopyGraph(ctx, layout, blobs, desc, oras.DefaultCopyGraphOptions); err != nil {
		return err
	}
	note, err := json.Marshal(ocispec.Descriptor{MediaType: desc.MediaType, Digest: desc.Digest, Size: desc.Size})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Join(k.dir, "items"), ".new-*") // one of its own, since two may write the same note
	if err != nil {
		return err
	}
	_, err = tmp.Write(note)
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), k.note(item))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// size is the bytes of what is kept.
func (k kept) size() (bytes int64) {
	_ = filepath.WalkDir(k.dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // gone since, or not there
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			bytes += info.Size()
		}
		return nil
	})
	return bytes
}
