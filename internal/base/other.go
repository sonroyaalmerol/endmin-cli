//go:build !unix && !windows

package base

import (
	"errors"
	"os"
	"os/exec"
)

// Tree is a process tree that can be killed as a unit. A nil *Tree is a no-op.
type ProcTree struct {
	pid int
}

// Prepare is a no-op: this platform has no process groups.
func PrepareCmd(*exec.Cmd) {}

// Attach binds the already started process to a killable tree.
func AttachProcTree(proc *os.Process) (*ProcTree, error) {
	if proc == nil {
		return nil, os.ErrProcessDone
	}
	return &ProcTree{pid: proc.Pid}, nil
}

// Kill terminates the process. This platform has no process groups, so
// descendants are not part of the tree.
func (t *ProcTree) Kill() error {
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
func (t *ProcTree) Signal(os.Signal) error {
	return errors.ErrUnsupported
}

// Close releases the tree's bookkeeping.
func (t *ProcTree) Close() error {
	return nil
}

// KillGroup kills the process of pid, which must have been prepared by Prepare.
func KillPIDGroup(pid int) error {
	return (&ProcTree{pid: pid}).Kill()
}

func processAlive(int) bool {
	return true
}

const ownerLocksSupported = false

func closeAndRemove(path string, lock *os.File) error {
	removeErr := removeAll(path)
	var closeErr error
	if lock != nil {
		closeErr = lock.Close()
	}
	return errors.Join(removeErr, closeErr)
}

func scratchLockFile(*os.File) (bool, error) {
	return true, nil
}
