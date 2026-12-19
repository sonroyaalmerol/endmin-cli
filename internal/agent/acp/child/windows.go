//go:build windows

package child

import (
	"golang.org/x/sys/windows"
)

// Terminate asks the command to shut down gracefully. Windows has no SIGTERM, so
// a CTRL_BREAK_EVENT is delivered to the process group Prepare created; when the
// event cannot be generated the process is terminated instead.
func Terminate(cmd Command) error {
	c, ok := cmd.(Exec)
	if !ok {
		return cmd.Kill()
	}
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(c.Process.Pid)); err == nil {
		return nil
	}
	return KillGroup(c.Process)
}
