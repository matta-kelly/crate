// Command crate: the entry point. It reads -C once, then runs the verb the arguments name.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/matta-kelly/crate/internal/limit"
	"github.com/matta-kelly/crate/internal/record"
)

// version and commit are set by the release's -ldflags.
var (
	version = "dev"
	commit  = "unknown"
)

// verb runs with the arguments after its name. A usageError is the caller's mistake (exit 2), any other
// error a failure (exit 1).
type verb func(args []string) error

// verbs is the table every cut adds its verbs to: each verb's file registers it.
var verbs = map[string]verb{}

// server are the verbs that run on the git server, as its account: their record also goes to the system journal.
var server = map[string]bool{"apply": true, "hook": true, "queue": true, "postsubmit": true, "ship": true, "cache": true, "images": true, "artifacts": true, "npm": true}

// journalOn is whether the verb sends its record to the journal: a server verb does, unless CRATE_JOURNAL=off.
func journalOn(verb string) bool {
	return server[verb] && os.Getenv(record.JournalEnv) != "off"
}

func register(name string, v verb) { verbs[name] = v }

type usageError string

func (e usageError) Error() string { return "usage: " + string(e) }

func usagef(format string, a ...any) error { return usageError(fmt.Sprintf(format, a...)) }

// helpRequest is -h, -help or --help: the usage goes to stdout, and crate exits 0.
type helpRequest string

func (e helpRequest) Error() string { return "usage: " + string(e) }

// parseFlags parses a verb's flags as the flag package does: -h, -help or --help asks for the usage, and a flag the verb
// does not define is a usage error. Every verb parses its arguments, so a flag is never taken for a path.
func parseFlags(flags *flag.FlagSet, usage string, args []string) error {
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return helpRequest(usage)
	}
	if err != nil {
		return usagef("%s: %v", usage, err)
	}
	return nil
}

// operands are the arguments of a verb with no flags of its own, after parseFlags.
func operands(name, usage string, args []string) ([]string, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	if err := parseFlags(flags, usage, args); err != nil {
		return nil, err
	}
	return flags.Args(), nil
}

// commandExit is a run whose command exited with code: crate exits with the same code, and says nothing.
type commandExit int

func (e commandExit) Error() string { return fmt.Sprintf("the command exited %d", int(e)) }

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	err := dispatch(args)
	if err == nil {
		return 0
	}
	var exit commandExit
	if errors.As(err, &exit) {
		return int(exit)
	}
	var help helpRequest
	if errors.As(err, &help) {
		fmt.Println(help.Error())
		return 0
	}
	fmt.Fprintf(os.Stderr, "crate: %v\n", err)
	var usage usageError
	if errors.As(err, &usage) {
		return 2
	}
	return 1
}

func dispatch(args []string) error {
	flags := flag.NewFlagSet("crate", flag.ContinueOnError)
	path := flags.String("C", "", "")
	wantVersion := flags.Bool("version", false, "")
	if err := parseFlags(flags, fmt.Sprintf("crate [-C <path>] <%s> ...", verbNames()), args); err != nil {
		return err
	}
	if *wantVersion {
		fmt.Printf("crate %s %s\n", version, commit)
		return nil
	}
	if flags.NArg() == 0 {
		return usagef("crate [-C <path>] <%s> ...", verbNames())
	}
	run, ok := verbs[flags.Arg(0)]
	if !ok {
		return usagef("crate [-C <path>] <%s> ...: no verb %q", verbNames(), flags.Arg(0))
	}
	if *path != "" {
		if err := os.Chdir(*path); err != nil {
			return err
		}
	}
	if err := limit.CheckScale(); err != nil {
		return err
	}
	record.Journal = journalOn(flags.Arg(0))
	return run(flags.Args()[1:])
}

func verbNames() string {
	names := make([]string, 0, len(verbs))
	for name := range verbs {
		names = append(names, name)
	}
	slices.Sort(names)
	return strings.Join(names, "|")
}
