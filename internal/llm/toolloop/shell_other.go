//go:build !unix && !windows

package toolloop

import "github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"

// shellCommand returns the argv prefix that runs command. Platforms that are
// neither Unix nor Windows only provide bash in practice, so the POSIX form is
// used there too.
func shellCommand(command string) []string {
	return []string{"bash", "-c", command}
}

// shellDialect is the language of the shell the bash tool runs.
func shellDialect() shell.Dialect { return shell.Sh }
