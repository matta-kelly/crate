package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/gate"
	"github.com/matta-kelly/crate/internal/github"
	"github.com/matta-kelly/crate/internal/machine"
)

func init() {
	register("init", initVerb)
	register("apply", applyVerb)
}

const (
	initUsage  = "crate init <bare> [<github url>]"
	applyUsage = "crate apply <file|->"
)

// initVerb makes or takes a bare repo and puts crate's hooks and rules on it.
func initVerb(args []string) error {
	args, err := operands("init", initUsage, args)
	if err != nil {
		return err
	}
	if len(args) < 1 || len(args) > 2 {
		return usagef("%s", initUsage)
	}
	github := ""
	if len(args) == 2 {
		github = args[1]
	}
	return initRepo(args[0], github, os.Stdout, true)
}

// installRoot is the folder that holds this binary's bin/ and hooks/, by the path crate was run by: the first path on
// the way from it to the binary itself, link by link, whose folder is bin/ beside a hooks/. So through a link to the
// install, a machine's /usr/local/lib/crate/current, it stays that link, and a repo's hooks follow the install to each
// new version; through a link to the binary alone, ~/.local/bin/crate, it is the install the link names. With no
// such path, it is the binary's own folder's.
func installRoot() (string, error) {
	path := os.Args[0]
	if !strings.Contains(path, "/") {
		if found, err := exec.LookPath(path); err == nil {
			path = found
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	for range 40 {
		root := filepath.Dir(filepath.Dir(path))
		if filepath.Base(filepath.Dir(path)) == "bin" {
			if info, err := os.Stat(filepath.Join(root, "hooks")); err == nil && info.IsDir() {
				return root, nil
			}
		}
		target, err := os.Readlink(path)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(self)), nil
}

// initRepo makes or takes the bare repo, sets its hooks to this install's, refuses non-fast-forwards, and hands push
// options to the hooks (crate.wait=no). Deletions are the door's to judge: only a queue entry may be deleted. With a
// GitHub url, main is copied there each time it moves: an https one, https://github.com/<owner>/<name>.git, with
// crate's GitHub App as its login (crate github-login, internal/github), so a repo needs no key of its own.
func initRepo(bare, github string, out io.Writer, say bool) error {
	root, err := installRoot()
	if err != nil {
		return err
	}
	git := func(args ...string) (string, error) {
		o, err := exec.Command("git", append([]string{"-C", bare}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(o)), err
	}
	if _, err := os.Stat(bare); os.IsNotExist(err) {
		if o, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", bare).CombinedOutput(); err != nil {
			return fmt.Errorf("git init %s: %s", bare, o)
		}
	}
	for _, kv := range [][2]string{{"core.hooksPath", filepath.Join(root, "hooks")}, {"receive.denyNonFastForwards", "true"},
		{"receive.denyDeletes", "false"}, {"receive.advertisePushOptions", "true"}} {
		if o, err := git("config", kv[0], kv[1]); err != nil {
			return fmt.Errorf("git config %s: %s", kv[0], o)
		}
	}
	if err := os.MkdirAll(filepath.Join(bare, "crate"), 0o755); err != nil {
		return err
	}
	if github != "" {
		if _, err := git("remote", "get-url", "github"); err == nil {
			_, err = git("remote", "set-url", "github", github)
			if err != nil {
				return err
			}
		} else if o, err := git("remote", "add", "github", github); err != nil {
			return fmt.Errorf("git remote add: %s", o)
		}
		// An https copy on GitHub logs in as crate's GitHub App: git asks crate github-login for each call's token, by the
		// repo's path. A deploy key made for the repo before (core.sshCommand, ~/.ssh/crate-<repo>) goes.
		if strings.HasPrefix(github, "https://github.com/") {
			for _, kv := range [][2]string{{"credential.https://github.com.helper", filepath.Join(root, "bin", "crate") + " github-login"},
				{"credential.https://github.com.useHttpPath", "true"}} {
				if o, err := git("config", kv[0], kv[1]); err != nil {
					return fmt.Errorf("git config %s: %s", kv[0], o)
				}
			}
			if _, err := git("config", "--get", "core.sshCommand"); err == nil {
				if o, err := git("config", "--unset", "core.sshCommand"); err != nil {
					return fmt.Errorf("git config --unset core.sshCommand: %s", o)
				}
			}
			if home, err := os.UserHomeDir(); err == nil {
				key := filepath.Join(home, ".ssh", "crate-"+strings.TrimSuffix(filepath.Base(bare), ".git"))
				for _, f := range []string{key, key + ".pub"} {
					if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
						return err
					}
				}
			}
		}
	}
	if say {
		fmt.Fprintf(out, "crate: %s keeps main through its merge queue\n", bare)
	}
	return nil
}

// applyVerb makes this server match its declaration, KEY=value lines: GIT_HOME, where the bare repos live;
// GITHUB_BASE, the url each repo's copy goes to, before /<repo>.git; REPOS, the repos; INTAKE, the branches on each
// copy whose heads enter the queue (gate.Intake), none when unset. Safe to run again: it inits each repo, seeds a new
// one's main from GitHub, takes in the intake's new heads, copies to GitHub what it missed (gate.CatchUp), and starts the worker of a repo whose queue holds changes,
// so a worker that stopped is started again, and the publish of a new main not yet published, so a failed one is
// tried again. For a repo whose queue holds changes it prints one line, crate: queue repo=<repo> depth=<changes>
// oldest=<seconds the oldest has waited>, so a queue that stops moving shows in the server's log. The binary's own
// version is its install's.
func applyVerb(args []string) error {
	args, err := operands("apply", applyUsage, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return usagef("%s", applyUsage)
	}
	var in io.Reader = os.Stdin
	if args[0] != "-" {
		f, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	values := map[string]string{}
	scan := bufio.NewScanner(in)
	for scan.Scan() {
		key, value, ok := strings.Cut(scan.Text(), "=")
		if !ok {
			continue
		}
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		values[key] = value
	}
	gitHome, base := values["GIT_HOME"], values["GITHUB_BASE"]
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(gitHome, "~") {
		gitHome = home + gitHome[1:]
	}
	if gitHome == "" || base == "" {
		return usagef("crate apply: GIT_HOME and GITHUB_BASE are needed")
	}
	if err := os.MkdirAll(gitHome, 0o755); err != nil {
		return err
	}
	intake := strings.Fields(values["INTAKE"])
	if _, err := gate.IntakeSpecs(intake); err != nil {
		return usagef("crate apply: %v", err)
	}
	failed := false
	// A paused machine starts no check until its probe passes (internal/machine/health.go).
	if h, err := machine.ReadHealth(); err != nil {
		fmt.Fprintf(os.Stderr, "crate: the machine's health: %v\n", err)
		failed = true
	} else if h.Paused != "" {
		if err := machine.Probe(context.Background()); err != nil {
			fmt.Printf("crate: the machine stays paused (since %s: %s); its probe: %v\n", h.Since.Format(time.RFC3339), h.Paused, err)
		} else if err := machine.Passed(); err != nil {
			fmt.Fprintf(os.Stderr, "crate: the machine's health: %v\n", err)
			failed = true
		} else {
			fmt.Printf("crate: the machine is well again: its probe passed (it paused on: %s)\n", h.Paused)
		}
	}
	// the account of the queue has no round of its own, and each dev image its checks made
	if err := devimage.Round(context.Background(), time.Now(), true, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "crate: the old dev images: %v\n", err)
	}
	for _, repo := range strings.Fields(values["REPOS"]) {
		bare := filepath.Join(gitHome, repo+".git")
		if err := initRepo(bare, base+"/"+repo+".git", os.Stdout, false); err != nil {
			return err
		}
		if exec.Command("git", "-C", bare, "rev-parse", "-q", "--verify", "refs/heads/main").Run() == nil {
			if r, err := gate.Open(bare); err == nil {
				if err := r.Intake(intake, os.Stdout); err != nil {
					fmt.Fprintf(os.Stderr, "crate: %s: %v\n", repo, err)
					failed = true
				}
				if err := r.FixLogs(); err != nil {
					fmt.Fprintf(os.Stderr, "crate: %s: the logs' folder and modes: %v\n", repo, err)
				}
				if n, err := r.Sweep(time.Now()); err != nil {
					fmt.Fprintf(os.Stderr, "crate: %s: the run output's sweep: %v\n", repo, err)
				} else if n > 0 {
					fmt.Printf("crate: %s: %d run outputs older than %d days removed\n", repo, n, int(gate.OutputKeep.Hours()/24))
				}
				r.DropKept(os.Stdout)
				r.CatchUp(os.Stdout) // before the worker's start, whose npm release needs the tag on GitHub
				state, side, err := r.StartWorker()
				if err = errors.Join(err, side); err != nil {
					fmt.Fprintf(os.Stderr, "crate: %s: %v\n", repo, err)
					failed = true
				}
				if state == "" {
					state = "error"
				}
				if depth, oldest, err := r.Waiting(time.Now()); err == nil && depth > 0 {
					fmt.Printf("crate: queue repo=%s depth=%d oldest=%d worker=%s\n", repo, depth, int(oldest.Seconds()), state)
				}
			}
			continue
		}
		if exec.Command("git", "-C", bare, "fetch", "-q", "github", "main:refs/heads/main").Run() == nil {
			sha, _ := exec.Command("git", "-C", bare, "rev-parse", "--short", "main").Output()
			fmt.Printf("crate: %s seeded from GitHub's main (%s)\n", repo, strings.TrimSpace(string(sha)))
			continue
		}
		fmt.Fprintf(os.Stderr, "crate: %s has no main: GitHub refused the fetch. Is crate's GitHub App installed on it, and its login in %s?\n",
			repo, github.Dir())
		failed = true
	}
	if failed {
		return commandExit(1)
	}
	return nil
}
