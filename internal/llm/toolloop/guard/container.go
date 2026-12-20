package guard

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

// ContainerRefusal is why a container the command leaves running is
// refused: its engine keeps it, so killing the command's processes does
// not stop it, and nothing else would.
const ContainerRefusal = "That leaves a container running that its engine keeps after the command ends, and nothing would stop it. " +
	"For something the work needs for a while, such as a database for tests, start it with lease_start, with this command as start and the command that removes it as stop, so the harness stops it. " +
	"Without lease_start, run it in the foreground with --rm under the background tool, which stops it with the session."

var (
	engines  = []string{"docker", "podman", "nerdctl"}
	composes = []string{"docker-compose", "podman-compose"}
	// runValues are the short flags of run that take a value, so the image
	// after one is not read as a flag.
	runValues = "acehlmpuvw"
)

// DetachesContainer says whether command starts a container that outlives
// it: run or create with --detach, start without --attach, or compose up
// with --detach.
func DetachesContainer(command string) bool {
	script, err := shell.Parse(shell.Sh, command)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(script.Calls, func(call shell.Call) bool {
		name := filepath.Base(call.Name)
		args := callArgs(call)
		switch {
		case slices.Contains(engines, name):
			sub, rest := subcommand(args)
			if sub == "container" {
				sub, rest = subcommand(rest)
			}
			if sub == "compose" {
				return composeDetaches(rest)
			}
			switch sub {
			case "run":
				return runDetaches(rest)
			case "start":
				return !hasFlag(rest, 'a', "--attach")
			}
		case slices.Contains(composes, name):
			return composeDetaches(args)
		}
		return false
	})
}

// subcommand is the first argument that is no flag, and what follows it.
func subcommand(args []string) (string, []string) {
	for i, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			return arg, args[i+1:]
		}
	}
	return "", nil
}

func composeDetaches(args []string) bool {
	sub, rest := subcommand(args)
	return sub == "up" && hasFlag(rest, 'd', "--detach")
}

// runDetaches reads run's flags up to the image, past which the arguments
// are the container's own.
func runDetaches(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return false
		case arg == "--detach" || strings.HasPrefix(arg, "--detach=") && arg != "--detach=false":
			return true
		case strings.HasPrefix(arg, "--"):
			if !strings.Contains(arg, "=") && !booleanRunFlag(arg) {
				i++
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			if strings.ContainsRune(arg[1:], 'd') && !strings.ContainsAny(arg[1:len(arg)-1], runValues) {
				return true
			}
			if strings.ContainsRune(runValues, rune(arg[len(arg)-1])) {
				i++
			}
		default:
			return false
		}
	}
	return false
}

func booleanRunFlag(flag string) bool {
	switch flag {
	case "--rm", "--interactive", "--tty", "--privileged", "--init", "--publish-all", "--read-only", "--sig-proxy", "--no-healthcheck", "--quiet", "--replace":
		return true
	}
	return false
}

func hasFlag(args []string, short byte, long string) bool {
	return slices.ContainsFunc(args, func(arg string) bool {
		return arg == long || strings.HasPrefix(arg, long+"=") && arg != long+"=false"
	}) || hasShellShortFlag(args, short)
}
