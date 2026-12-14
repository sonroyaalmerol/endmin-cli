//go:build unix

package proctree

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Tree is a process tree that can be killed as a unit. A nil *Tree is a no-op.
type Tree struct {
	pid int
}

// Prepare makes cmd the leader of a new process group so every descendant
// inherits the group a later Kill targets.
func Prepare(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// Attach binds the already started process to a killable tree.
func Attach(proc *os.Process) (*Tree, error) {
	if proc == nil {
		return nil, os.ErrProcessDone
	}
	return &Tree{pid: proc.Pid}, nil
}

// Kill terminates every process in the tree's process group.
func (t *Tree) Kill() error {
	if t == nil || t.pid <= 0 {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-t.pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// Signal delivers a graceful signal to every process in the tree's group.
func (t *Tree) Signal(sig os.Signal) error {
	if t == nil || t.pid <= 0 {
		return os.ErrProcessDone
	}
	value, ok := sig.(syscall.Signal)
	if !ok {
		return errors.New("proctree: unsupported signal")
	}
	err := syscall.Kill(-t.pid, value)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// Close releases the tree's bookkeeping. Unix process groups need no handle,
// so the group simply stays addressable by pid until it dies.
func (t *Tree) Close() error {
	return nil
}

// KillGroup kills the process group of pid, which must have been prepared by
// Prepare.
func KillGroup(pid int) error {
	return (&Tree{pid: pid}).Kill()
}
