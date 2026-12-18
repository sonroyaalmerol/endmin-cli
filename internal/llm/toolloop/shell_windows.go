//go:build windows

package toolloop

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// shellCommand returns the argv prefix that runs command, translating the bash
// tool's contract to whatever shell is available on Windows. The order is:
//
//  1. ENDMIN_SHELL, so users can pin a specific shell,
//  2. bash.exe (Git for Windows, MSYS2) which accepts `-c`,
//  3. pwsh.exe then powershell.exe, which accept `-Command`,
//  4. COMSPEC (cmd.exe), which accepts `/d /s /c`.
//
// The bash tool name and schema are unchanged so agent prompts stay portable.
func shellCommand(command string) []string {
	if shell := strings.TrimSpace(os.Getenv("ENDMIN_SHELL")); shell != "" {
		return append(shellInvocation(shell), command)
	}
	for _, name := range []string{"bash.exe", "bash"} {
		if path, err := exec.LookPath(name); err == nil {
			return []string{path, "-c", command}
		}
	}
	for _, name := range []string{"pwsh.exe", "powershell.exe"} {
		if path, err := exec.LookPath(name); err == nil {
			return append(shellInvocation(path), command)
		}
	}
	shell := strings.TrimSpace(os.Getenv("COMSPEC"))
	if shell == "" {
		shell = "cmd.exe"
	}
	return append(shellInvocation(shell), command)
}

// shellInvocation splits a shell command line into argv and appends the flag
// that shell needs before a command string, so values such as
// `bash --noprofile` or `pwsh -NoLogo` keep working.
func shellInvocation(shell string) []string {
	fields := strings.Fields(shell)
	if len(fields) == 0 {
		fields = []string{shell}
	}
	return append(fields, shellExecFlag(fields[0])...)
}

// shellExecFlag maps a shell binary to its run-command flag.
func shellExecFlag(binary string) []string {
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(binary), ".exe"))
	switch name {
	case "cmd":
		return []string{"/d", "/s", "/c"}
	case "pwsh", "powershell":
		return []string{"-NoProfile", "-NonInteractive", "-Command"}
	default:
		return []string{"-c"}
	}
}

// shellDialect is the language of the shell the bash tool runs.
func shellDialect() shell.Dialect {
	switch name := strings.ToLower(strings.TrimSuffix(filepath.Base(shellCommand("")[0]), ".exe")); name {
	case "pwsh", "powershell":
		return shell.PowerShell
	case "cmd":
		return shell.Cmd
	}
	return shell.Sh
}
