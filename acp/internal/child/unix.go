//go:build unix

package child

import (
	"syscall"
)

// Terminate asks the command to shut down gracefully. Unix delivers SIGTERM to
// the process itself; descendants share the process group a later kill targets.
func Terminate(cmd Command) error {
	return cmd.Signal(syscall.SIGTERM)
}
