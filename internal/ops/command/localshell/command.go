// Package localshell selects the interpreter and dialect for a workspace command.
package localshell

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

type Command struct {
	Dialect shell.Dialect
	Args    []string
}

func Resolve(script string) Command {
	if runtime.GOOS != "windows" {
		return Command{shell.Sh, []string{"bash", "-c", script}}
	}
	return windowsCommand(script)
}

func windowsCommand(script string) Command {
	if value := strings.TrimSpace(os.Getenv("ENDMIN_SHELL")); value != "" {
		if _, err := exec.LookPath(value); err == nil {
			return invocation([]string{value}, script)
		}
		if strings.HasPrefix(value, `"`) {
			if path, flags, ok := strings.Cut(value[1:], `"`); ok {
				return invocation(append([]string{path}, strings.Fields(flags)...), script)
			}
		}
		return invocation(strings.Fields(value), script)
	}
	for _, name := range []string{"bash.exe", "bash", "pwsh.exe", "powershell.exe"} {
		if path, err := exec.LookPath(name); err == nil {
			return invocation([]string{path}, script)
		}
	}
	return invocation([]string{cmp.Or(strings.TrimSpace(os.Getenv("COMSPEC")), "cmd.exe")}, script)
}

func invocation(args []string, script string) Command {
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(args[0])), ".exe")
	switch name {
	case "cmd":
		return Command{shell.Cmd, append(args, "/d", "/s", "/c", script)}
	case "pwsh", "powershell":
		return Command{shell.PowerShell, append(args, "-NoProfile", "-NonInteractive", "-Command", script)}
	default:
		return Command{shell.Sh, append(args, "-c", script)}
	}
}
