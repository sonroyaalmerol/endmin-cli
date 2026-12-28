// Package cmdrules checks the arguments of single commands, to tell whether
// they only read.
package cmdrules

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Rule checks the arguments of one command; nil means they only read.
type Rule func(args []string) error

// Propose is what a model can do instead, where it has a tool for changes.
const Propose = "; a change goes through ops_exec with why and check"

const (
	OutputFlag     = "--output"
	followFlag     = "--follow"
	fileFlag       = "--file"
	execFlag       = "--exec"
	listFlag       = "--list"
	ListVerb       = "list"
	KubeconfigFlag = "--kubeconfig"
	logsSubcommand = "logs"
	versionFlag    = "--version"
	outputFormat   = "--output-format"
	decodeFlag     = "--decode"
	verboseFlag    = "--verbose"
	helpFlag       = "--help"
	versionVerb    = "version"
	inspectVerb    = "inspect"
	getVerb        = "get"
	getFlag        = "--get"
)

// Positionals are the arguments that are not flags or flag values.
func Positionals(args []string, withValue ...string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return append(out, args[i+1:]...)
		case strings.HasPrefix(arg, "-"):
			if slices.Contains(withValue, arg) {
				i++
			}
		default:
			out = append(out, arg)
		}
	}
	return out
}

// AnyArgs is the rule of commands that only read whatever their arguments.
func AnyArgs([]string) error { return nil }

// firstPositional is the index of the first argument that is not a flag or a
// flag's value, or -1.
func firstPositional(args []string, withValue ...string) int {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--":
			if i+1 < len(args) {
				return i + 1
			}
			return -1
		case strings.HasPrefix(arg, "-"):
			if slices.Contains(withValue, arg) {
				i++
			}
		default:
			return i
		}
	}
	return -1
}

// Refuse lists flags that make an otherwise read-only command write, wait
// forever or run other commands. A flag matches exactly or as --flag=value.
func Refuse(flags ...string) Rule {
	return func(args []string) error {
		for _, arg := range args {
			name, _, _ := strings.Cut(arg, "=")
			if slices.Contains(flags, name) {
				return fmt.Errorf("%s is not allowed here", arg)
			}
			// Bundled short flags, such as -fn for tail.
			if len(arg) > 2 && arg[0] == '-' && arg[1] != '-' {
				for _, short := range arg[1:] {
					if slices.Contains(flags, "-"+string(short)) {
						return fmt.Errorf("-%c is not allowed here", short)
					}
				}
			}
		}
		return nil
	}
}

// RefuseExact is Refuse for programs whose options are never bundled.
func RefuseExact(flags ...string) Rule {
	return func(args []string) error {
		for _, arg := range args {
			if name, _, _ := strings.Cut(arg, "="); slices.Contains(flags, name) {
				return fmt.Errorf("%s is not allowed here", arg)
			}
		}
		return nil
	}
}

// xxd writes a file when it is given a second name.
func XxdRule(args []string) error {
	if len(Positionals(args, "-c", "-g", "-l", "-o", "-s", "-n", "-cols", "-len", "-seek")) > 1 {
		return errors.New("a second file argument would be written; give xxd at most one input")
	}
	return nil
}

func FlagsOnly(args []string) error {
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			return fmt.Errorf("%q would change the system; only flags are allowed", arg)
		}
	}
	return nil
}

func NoArgs(args []string) error {
	if len(args) > 0 {
		return errors.New("arguments would change the system; run it without any")
	}
	return nil
}

// Subcommands allows the command only with one of the listed subcommands as
// its first positional argument; withValue names global flags that take one.
func Subcommands(allowed []string, withValue []string, nested map[string]Rule) Rule {
	return func(args []string) error {
		at := firstPositional(args, withValue...)
		if at < 0 {
			return nil
		}
		sub := args[at]
		if check, ok := nested[sub]; ok {
			// A nested rule sees everything after its subcommand, flags
			// included, so it can refuse them.
			return check(args[at+1:])
		}
		if !slices.Contains(allowed, sub) {
			return fmt.Errorf("%s is not a read-only subcommand; read-only ones are %s", sub, strings.Join(allowed, ", "))
		}
		return nil
	}
}

func Require(flag string, alternatives ...string) Rule {
	return func(args []string) error {
		for _, arg := range args {
			name, _, _ := strings.Cut(arg, "=")
			if name == flag || slices.Contains(alternatives, name) {
				return nil
			}
		}
		return fmt.Errorf("add %s so the command ends on its own", flag)
	}
}

func All(checks ...Rule) Rule {
	return func(args []string) error {
		for _, check := range checks {
			if err := check(args); err != nil {
				return err
			}
		}
		return nil
	}
}

func OnlyFlags(allowed ...string) Rule {
	return func(args []string) error {
		for _, arg := range args {
			if !slices.Contains(allowed, arg) {
				return fmt.Errorf("%q could change the system; only %s are allowed", arg, strings.Join(allowed, " "))
			}
		}
		return nil
	}
}
