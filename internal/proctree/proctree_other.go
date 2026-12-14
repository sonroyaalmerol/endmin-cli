//go:build !unix && !windows

package proctree

import (
	"errors"
	"os"
	"os/exec"
)

// Tree is a process tree that can be killed as a unit. A nil *Tree is a no-op.
type Tree struct {
	pid int
}

// Prepare is a no-op: this platform has no process groups.
func Prepare(*exec.Cmd) {}

// Attach binds the already started process to a killable tree.
func Attach(proc *os.Process) (*Tree, error) {
	if proc == nil {
		return nil, os.ErrProcessDone
	}
	return &Tree{pid: proc.Pid}, nil
}

// Kill terminates the process. This platform has no process groups, so
// descendants are not part of the tree.
func (t *Tree) Kill() error {
	if t == nil || t.pid <= 0 {
		return os.ErrProcessDone
	}
	proc, err := os.FindProcess(t.pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}

// Signal reports that this platform cannot deliver a graceful signal to an
// arbitrary child process; callers fall back to Kill.
func (t *Tree) Signal(os.Signal) error {
	return errors.ErrUnsupported
}

// Close releases the tree's bookkeeping.
func (t *Tree) Close() error {
	return nil
}

// KillGroup kills the process of pid, which must have been prepared by Prepare.
func KillGroup(pid int) error {
	return (&Tree{pid: pid}).Kill()
}
