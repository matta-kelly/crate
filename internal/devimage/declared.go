package devimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/matta-kelly/crate/internal/fault"
	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/machine"
	"github.com/matta-kelly/crate/internal/member"
	"github.com/matta-kelly/crate/internal/process"
)

// A declared image ([[images]] in crate.toml) is built as a dev image is, by a rootless podman build of the commit's own
// files, and named by what made it. Its context is the commit's tree as git holds it, never a checkout: each file's
// mode is the build's (0644, or 0755 for an executable), whatever the machine's umask, and the build makes no
// /etc/hostname of its own, so a RUN step that writes one keeps it. So the same commit builds the same image on any
// machine.

// InputsHash is the hash of the inputs at rev: git's tree entries of them, which hold each file's blob hash and path,
// so one commit gives one hash on every machine. 16 lowercase hex. A missing input is the change's fault.
func InputsHash(root, rev string, inputs []string) (string, error) {
	for _, in := range inputs {
		entry, err := git(root, "ls-tree", rev, "--", in)
		if err != nil {
			return "", err
		}
		if entry == "" {
			return "", fault.Change(fmt.Errorf("inputs: no %s at %s", in, rev))
		}
	}
	entries, err := git(root, append([]string{"ls-tree", "-r", rev, "--"}, inputs...)...)
	if err != nil {
		return "", err
	}
	return hashOf(entries), nil
}

// Changed says the commits from base to rev touch the inputs.
func Changed(root, base, rev string, inputs []string) (bool, error) {
	out, err := git(root, append([]string{"diff", "--name-only", base, rev, "--"}, inputs...)...)
	return strings.TrimSpace(out) != "", err
}

// BuildNumber is the tag of the image the inputs make at rev: the build number of the last first-parent commit of rev
// that changed them, the count of first-parent commits up to it. A later change to them has a larger number, so an
// update bot orders the tags as versions, and a change elsewhere in the repo leaves the tag as it is.
func BuildNumber(root, rev string, inputs []string) (string, error) {
	last, err := git(root, append([]string{"log", "-1", "--first-parent", "--format=%H", rev, "--"}, inputs...)...)
	if err != nil {
		return "", err
	}
	last = strings.TrimSpace(last)
	if last == "" {
		return "", fmt.Errorf("no commit of %s changed %s", rev, strings.Join(inputs, " "))
	}
	count, err := git(root, "rev-list", "--count", "--first-parent", last)
	if err != nil {
		return "", err
	}
	n, err := strconv.Atoi(strings.TrimSpace(count))
	if err != nil {
		return "", fmt.Errorf("the build number of %s: %w", last, err)
	}
	return strconv.Itoa(n), nil
}

// BuildAt builds rev's tree from containerfile, a path in it, as tag in this machine's store, in placement, and the end
// of ctx stops it. A build that fails is the change's when the build itself said no (fault.Own).
func BuildAt(ctx context.Context, root, rev, containerfile, tag string, placement machine.Placement, out io.Writer) error {
	return buildTree(ctx, root, rev, []string{"-f", containerfile, "-t", tag}, placement, out)
}

// Stamp makes stamped from the image kept, in this machine's store: the same layers, with flags (ship.ImageFlags) set on
// its manifest and config. It is what puts a commit and a version on an image that was built before either was known, as
// a check builds it by the hash of its inputs and the green main publishes it under its tag. The Containerfile is one
// FROM line and reaches no registry.
func Stamp(ctx context.Context, kept, stamped string, flags []string, out io.Writer) error {
	dir, err := os.MkdirTemp("", "crate-stamp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	args := append([]string{"build", "--no-hostname", "--pull=never", "-t", stamped}, flags...)
	args = append(args, "-f", "-", dir)
	if err := run(ctx, call{name: "podman build", limit: limit.Build(), dir: dir, prog: "podman", args: args,
		stdin: strings.NewReader("FROM " + kept + "\n")}, out, out); err != nil {
		return fault.Own(err)
	}
	return nil
}

// RemoveImage takes tag out of this machine's store.
func RemoveImage(tag string) {
	_, _ = lookup(context.Background(), call{name: "podman image rm", prog: "podman", args: []string{"image", "rm", "-f", tag}}, io.Discard)
}

// ExportAt builds rev's tree from containerfile, a path in it, with VERSION=version as its build argument, and writes
// the files of its last stage to dest, a folder that must not exist (podman build --output). The build's image is not
// kept. The end of ctx stops it; a build that fails is the change's (fault.Own).
func ExportAt(ctx context.Context, root, rev, containerfile, version, dest string, out io.Writer) error {
	iid, err := os.CreateTemp("", "crate-artifact-iid-")
	if err != nil {
		return err
	}
	iid.Close()
	defer os.Remove(iid.Name())
	err = buildTree(ctx, root, rev, []string{"-f", containerfile, "--build-arg", "VERSION=" + version,
		"--output", "type=local,dest=" + dest, "--iidfile", iid.Name()}, "", out)
	if id, _ := os.ReadFile(iid.Name()); len(id) > 0 {
		_, _ = lookup(context.Background(), call{name: "podman image rm", prog: "podman",
			args: []string{"image", "rm", "-f", strings.TrimSpace(string(id))}}, io.Discard)
	}
	return err
}

// buildTree runs podman build with args on rev's tree, as git holds it, in placement.
func buildTree(ctx context.Context, root, rev string, args []string, placement machine.Placement, out io.Writer) error {
	dir, err := os.MkdirTemp("", "crate-image-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tree, err := treeOf(ctx, root, rev, out)
	if err != nil {
		return err
	}
	if err := run(ctx, call{name: "tar", limit: limit.Git(), dir: dir, prog: "tar", args: []string{"-x", "-C", dir},
		stdin: tree}, out, out); err != nil {
		return err
	}
	full := []string{"build", "--no-hostname"}
	if placement != "" {
		full = append(full, "--cgroup-parent="+string(placement))
	}
	full = append(append(full, args...), dir)
	return fault.Own(run(ctx, call{name: "podman build", limit: limit.Build(), dir: dir, prog: "podman", args: full, in: placement}, out, out))
}

// InStore says this machine's store holds the tag. Exit 1 of `image exists` is its answer "no"; any other failure is
// podman's, with its own message. A store that is busy is waited for (lookup), until ctx ends or the caller's budget
// of waiting (process.EnsureBudget) is spent, and then the answer is process.ErrNotKnown.
func InStore(ctx context.Context, tag string) (bool, error) {
	var errb bytes.Buffer
	_, err := lookup(ctx, call{name: "podman image exists", prog: "podman", args: []string{"image", "exists", tag}}, &errb)
	if process.ExitCode(err) == 1 {
		return false, nil
	}
	if err != nil && !errors.Is(err, process.ErrNotKnown) {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return false, fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err == nil, err
}

// Copy sends this machine's local image to the registry as dest, logged in by authfile.
func Copy(local, dest, authfile string, stderr io.Writer) error {
	return push(local, dest, authfile, stderr)
}

// hashOf is the 16 hex of the sha256 of s.
func hashOf(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))[:16] }

// TestIn runs test in the image tag, with no network, on rev's tree: the image proves what it holds from inside, and
// nothing of the repo's runs on this machine. A test that fails is the change's (fault.Own).
func TestIn(ctx context.Context, root, rev, tag, test string, placement machine.Placement, out io.Writer) error {
	return testIn(ctx, "the image's test", root, rev, tag, test, placement, out)
}

func testIn(ctx context.Context, name, root, rev, tag, test string, placement machine.Placement, out io.Writer) error {
	tree, err := treeOf(ctx, root, rev, out)
	if err != nil {
		return err
	}
	contain, err := member.Contain(member.Caps)
	if err != nil {
		return err
	}
	args := append([]string{"run", "-i", "--rm", "--network", "none", "--pull", "never"}, contain...)
	if placement != "" {
		args = append(args, "--cgroup-parent="+string(placement))
	}
	args = append(args, tag, "sh", "-c", "mkdir -p /tmp/test && tar -x -C /tmp/test && cd /tmp/test && "+test)
	return fault.Own(run(ctx, call{name: name, limit: limit.Smoke(), prog: "podman", args: args, stdin: tree, in: placement}, out, out))
}

// treeOf is rev's tree as git holds it, as a tar. git's tar.umask of 0022: the modes are git's own, 0644 and 0755, never the
// checkout's.
func treeOf(ctx context.Context, root, rev string, out io.Writer) (*bytes.Buffer, error) {
	var tree bytes.Buffer
	err := run(ctx, call{name: "git archive", limit: limit.Git(), dir: root, prog: "git",
		args: []string{"-c", "tar.umask=0022", "archive", rev}}, &tree, out)
	return &tree, err
}
