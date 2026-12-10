package main

import (
	"context"
	"os"

	"github.com/matta-kelly/crate/internal/github"
)

func init() { register("github-login", githubLoginVerb) }

const githubLoginUsage = "crate github-login <get|store|erase>"

// githubLoginVerb is git's credential helper for a bare repo's copy on GitHub (credential.helper, set by crate init):
// for get, the token of the repo's installation of crate's GitHub App (internal/github).
func githubLoginVerb(args []string) error {
	args, err := operands("github-login", githubLoginUsage, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return usagef("%s", githubLoginUsage)
	}
	return github.Credential(context.Background(), args[0], os.Stdin, os.Stdout)
}
