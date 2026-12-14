//go:build !unix && !windows

package acp

import (
	"os"
	"os/exec"

	"github.com/sonroyaalmerol/endmin-cli/internal/proctree"
)

// setProcAttr is a no-op: this platform has no process groups.
func setProcAttr(*exec.Cmd) {}

// termTree asks the command to shut down gracefully.
func termTree(cmd Command) error {
	if cmd == nil {
		return nil
	}
	return cmd.Kill()
}

// killTree kills the process tree of the command.
func killTree(cmd Command) error {
	if cmd == nil {
		return nil
	}
	return cmd.Kill()
}

// killProcessGroup kills an already started process.
func killProcessGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	return proctree.KillGroup(proc.Pid)
}
