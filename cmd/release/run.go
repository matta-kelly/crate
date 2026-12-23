package main

import (
	"context"
	"strings"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/process"
)

func git(args ...string) (string, error) {
	return process.Output(context.Background(), process.Call{Prog: "git", Args: args, Limit: limit.Git()})
}

func gh(args ...string) (string, error) {
	name := "gh " + args[0] + " " + args[1]
	if len(args) > 2 && !strings.HasPrefix(args[2], "-") {
		name += " " + args[2]
	}
	return process.Output(context.Background(), process.Call{Name: name, Prog: "gh", Args: args, Limit: limit.Gh()})
}

// release is `gh release <sub> <tag> ...` on crate's repo. The asset, when there is one, comes last.
func release(sub, tag string, rest ...string) (string, error) {
	return gh(append([]string{"release", sub, tag, "--repo", repo}, rest...)...)
}
