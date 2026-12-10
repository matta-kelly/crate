package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/matta-kelly/crate/internal/devimage"
	"github.com/matta-kelly/crate/internal/machine"
)

func init() { register("dev-image", devImage) }

const devImageUsage = "crate [-C <path>] dev-image <hash|ref|local> [--rev <commit>]"

func devImage(args []string) error {
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	flags := flag.NewFlagSet("dev-image", flag.ContinueOnError)
	rev := flags.String("rev", "", "")
	if err := parseFlags(flags, devImageUsage, args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return usagef("%s", devImageUsage)
	}
	if !slices.Contains([]string{"hash", "ref", "local"}, sub) {
		return usagef("%s", devImageUsage)
	}
	if *rev != "" && sub == "local" {
		return usagef("dev-image local builds from a checkout: --rev is for hash and ref")
	}

	root, err := devimage.Toplevel(".")
	if err != nil {
		if *rev == "" {
			return err
		}
		root = "." // a bare repo holds the commit with no checkout
	}
	o := devimage.Options{Root: root, Rev: *rev, Stderr: os.Stderr}

	var result string
	switch sub {
	case "hash":
		result, err = devimage.Hash(o)
	case "ref":
		result, err = devimage.Ref(o)
	default: // local may start a container
		var placement machine.Placement
		if placement, err = placeBuild(); err != nil {
			return err
		}
		result, _, err = devimage.Local(context.Background(), o, placement)
	}
	if err != nil {
		return err
	}
	fmt.Println(result)
	return nil
}

// placeBuild is where this machine runs a dev image's pull and build: the build slice under crate's own. It says once
// when the engine is remote and no slice of this machine can hold the build.
func placeBuild() (machine.Placement, error) {
	if os.Getenv("CONTAINER_HOST") != "" {
		fmt.Fprintln(os.Stderr, "crate: CONTAINER_HOST names a remote engine: crate places nothing and holds no slot")
		return "", nil
	}
	return machine.Default().Place(machine.Work, machine.Build)
}
