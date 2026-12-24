package devimage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/matta-kelly/crate/internal/process"
	"github.com/matta-kelly/crate/internal/state"
)

// A dev image goes by its age, and only in a round: a workspace that makes a new one never removes another's. Each image has
// a file whose time is its last use, and whose lock is held by who makes the image and by who removes it. The file stays, as
// one who waits for a lock would else hold one that nobody sees.

// unused is how long nobody used an image before it goes.
const unused = 7 * 24 * time.Hour

func useFile(tag string) string {
	return filepath.Join(filepath.Dir(ledgerPath()), "dev-image-uses", url.PathEscape(tag))
}

// Used notes that the image is used now.
func Used(tag string) error { return os.Chtimes(useFile(tag), time.Time{}, time.Now()) }

// take is the image alone, noted as used. It waits, until ctx ends, for another crate that makes or removes it.
func take(ctx context.Context, tag string, out io.Writer) (release func(), err error) {
	for said := false; ; time.Sleep(100 * time.Millisecond) {
		release, err := state.Lock(useFile(tag), false)
		switch {
		case err == nil:
			return release, Used(tag)
		case !errors.Is(err, syscall.EWOULDBLOCK):
			return nil, err
		case ctx.Err() != nil:
			return nil, fmt.Errorf("the dev image %s, which another crate makes: %w", tag, ctx.Err())
		case !said:
			said = true
			fmt.Fprintf(out, "crate: another crate makes the dev image %s now, and this one waits for it\n", tag)
		}
	}
}

// Round removes, or with no act only names, each image of the ledger that nobody used for a week, but the one that its repo
// used last. The week of one whose use is not known begins now. One that a container uses stays, as podman refuses, and one
// that a busy store does not answer for is for the next round.
func Round(ctx context.Context, now time.Time, act bool, out io.Writer) (err error) {
	ctx = process.Once(ctx)
	last, uses := map[string]string{}, map[string]time.Time{}
	for _, tag := range readLedger() {
		uses[tag] = now
		if info, e := os.Stat(useFile(tag)); e == nil {
			uses[tag] = info.ModTime()
		} else if act {
			release, e := take(ctx, tag, out)
			if err = errors.Join(err, e); e == nil {
				release()
			}
		}
		if image, _, _ := cutTag(tag); !uses[tag].Before(uses[last[image]]) {
			last[image] = tag
		}
	}
	for tag, used := range uses {
		if image, _, _ := cutTag(tag); last[image] == tag || now.Sub(used) < unused {
			continue
		}
		fmt.Fprintf(out, "the dev image %s: nobody used it for a week: remove\n", tag)
		if act {
			err = errors.Join(err, removeOld(ctx, tag, used))
		}
	}
	return err
}

// removeOld removes an image, unless somebody makes or used it since.
func removeOld(ctx context.Context, tag string, used time.Time) error {
	release, err := state.Lock(useFile(tag), false)
	if err != nil {
		return nil
	}
	defer release()
	if info, err := os.Stat(useFile(tag)); err != nil || !info.ModTime().Equal(used) {
		return err
	}
	_, _ = lookup(ctx, call{name: "podman image rm", prog: "podman", args: []string{"image", "rm", tag}}, io.Discard)
	if held, err := InStore(ctx, tag); err == nil && !held {
		return forget(tag)
	}
	return nil
}
