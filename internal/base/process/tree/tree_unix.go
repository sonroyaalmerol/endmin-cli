//go:build unix

// Package tree kills a process together with what it started.
package tree

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Tree is a process tree that can be killed as a unit. A nil *Tree is a no-op.
type ProcTree struct {
	pid int
}

// Prepare makes cmd the leader of a new process group so every descendant
// inherits the group a later Kill targets.
func PrepareCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// Attach binds the already started process to a killable tree.
func AttachProcTree(proc *os.Process) (*ProcTree, error) {
	if proc == nil {
		return nil, os.ErrProcessDone
	}
	return &ProcTree{pid: proc.Pid}, nil
}

// Kill terminates every process in the tree's process group.
func (t *ProcTree) Kill() error {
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
func (t *ProcTree) Signal(sig os.Signal) error {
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
func (t *ProcTree) Close() error {
	return nil
}

// KillGroup kills the process group of pid, which must have been prepared by
// Prepare.
func KillPIDGroup(pid int) error {
	return (&ProcTree{pid: pid}).Kill()
}

func Alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	if errors.Is(err, syscall.EPERM) {
		return true
	}
	if errors.Is(err, syscall.ESRCH) {
		return false
	}
	return true
}
