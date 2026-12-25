package system

import (
	"fmt"
	"strings"

	"github.com/matta-kelly/crate/internal/machine"
)

// Name is a workspace's name: <declared>-<folder>, so a second checkout in another folder is a workspace of its own. The
// folder is a branch's name as a rule, so what a DNS label cannot hold (a dot, a capital, a _) is written as one can.
// A checkout in a folder of the declared name is the name alone, as is one with no name declared, but for a name
// crate keeps for itself (router, build).
func Name(declared, folder string) string {
	if declared == "" {
		declared = folder
	}
	if declared == folder && folder != machine.Router && folder != machine.Build {
		return folder
	}
	return declared + "-" + dnsLabel(folder)
}

// dnsLabel is s in small letters, with a - for each other character that a DNS label cannot hold.
func dnsLabel(s string) string {
	return strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(s)), "-")
}

// CheckName refuses a name that is not a DNS label, and says why.
func CheckName(name string) error {
	if len(name) == 0 || len(name) > 63 {
		return fmt.Errorf("the name %q is not a DNS label: expected 1 to 63 characters", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		letter := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !letter && c != '-' {
			return fmt.Errorf("the name %q is not a DNS label: expected a-z, 0-9 and -", name)
		}
		if c == '-' && (i == 0 || i == len(name)-1) {
			return fmt.Errorf("the name %q is not a DNS label: expected no - at either end", name)
		}
	}
	return nil
}
