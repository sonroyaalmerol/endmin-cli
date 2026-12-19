//go:build !unix && !windows

package child

// Terminate asks the command to shut down gracefully.
func Terminate(cmd Command) error {
	return cmd.Kill()
}
