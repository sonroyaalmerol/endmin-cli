//go:build unix

package toolloop

import "github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"

// shellCommand returns the argv prefix that runs command through the POSIX
// shell the bash tool is named after.
func shellCommand(command string) []string {
	return []string{"bash", "-c", command}
}

// shellDialect is the language of the shell the bash tool runs.
func shellDialect() shell.Dialect { return shell.Sh }
