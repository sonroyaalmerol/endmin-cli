//go:build windows

package acp

import (
	"errors"
	"os"
	"os/exec"

	"golang.org/x/sys/windows"

	"github.com/sonroyaalmerol/endmin-cli/internal/proctree"
)

// setProcAttr puts the command in its own process group so a console control
// event can target the tree instead of the entire console.
func setProcAttr(cmd *exec.Cmd) {
	proctree.Prepare(cmd)
}

// termTree asks the command to shut down gracefully. Windows has no SIGTERM, so
// a CTRL_BREAK_EVENT is delivered to the process group Prepare created; when the
// event cannot be generated the process is terminated instead.
func termTree(cmd Command) error {
	if cmd == nil {
		return nil
	}
	proc := processOf(cmd)
	if proc == nil {
		return cmd.Kill()
	}
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(proc.Pid)); err == nil {
		return nil
	}
	return killTree(cmd)
}

// killTree kills the process tree of the command.
func killTree(cmd Command) error {
	if cmd == nil {
		return nil
	}
	if proc := processOf(cmd); proc != nil {
		return killProcessGroup(proc)
	}
	return cmd.Kill()
}

// killProcessGroup terminates the job object — or, when no job is available,
// the root process — of an already started process.
func killProcessGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	tree, err := proctree.Attach(proc)
	if err != nil {
		return err
	}
	return errors.Join(tree.Kill(), tree.Close())
}
