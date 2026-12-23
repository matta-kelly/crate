package main

import (
	"context"
	"os"

	"github.com/matta-kelly/crate/internal/system"
)

func init() { register("services", servicesVerb) }

const servicesUsage = "crate [-C <path>] services"

func servicesVerb(args []string) error {
	args, err := operands("services", servicesUsage, args)
	if err != nil {
		return err
	}
	if len(args) > 0 {
		return usagef("%s", servicesUsage)
	}
	w, err := openWorkspace()
	if err != nil {
		return err
	}
	held, err := w.system(system.Spec{Kind: system.Work, Out: os.Stderr}).Services(context.Background(), &w.home)
	if err == nil {
		held.Release()
	}
	return err
}
