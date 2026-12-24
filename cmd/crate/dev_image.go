package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/matta-kelly/crate/internal/devimage"
)

func init() { register("dev-image", devImage) }

const devImageUsage = "crate [-C <path>] dev-image <hash|ref> [--rev <commit>]"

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
	ask := map[string]func(devimage.Options) (string, error){"hash": devimage.Hash, "ref": devimage.Ref}[sub]
	if flags.NArg() > 0 || ask == nil {
		return usagef("%s", devImageUsage)
	}
	root, err := devimage.Toplevel(".")
	if err != nil {
		if *rev == "" {
			return err
		}
		root = "." // a bare repo holds the commit with no checkout
	}
	result, err := ask(devimage.Options{Root: root, Rev: *rev, Stderr: os.Stderr})
	if err != nil {
		return err
	}
	fmt.Println(result)
	return nil
}
