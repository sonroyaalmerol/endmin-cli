//go:build unix

package acp

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/sonroyaalmerol/endmin-cli/internal/proctree"
)

// setProcAttr puts the command in its own process group so the whole tree can
// be signalled or killed as a unit.
func setProcAttr(cmd *exec.Cmd) {
	proctree.Prepare(cmd)
}

// termTree asks the command to shut down gracefully. Unix delivers SIGTERM to
// the process itself; descendants share the process group a later kill targets.
func termTree(cmd Command) error {
	if cmd == nil {
		return nil
	}
	return cmd.Signal(syscall.SIGTERM)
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

// killProcessGroup kills the process group of an already started process.
func killProcessGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	tree, err := proctree.Attach(proc)
	if err != nil {
		return proc.Kill()
	}
	return errors.Join(tree.Kill(), tree.Close())
}
