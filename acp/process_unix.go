//go:build unix

package acp

import (
	"os"
	"os/exec"
	"syscall"
)

func setProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func killTree(cmd Command) error {
	if cmd == nil {
		return nil
	}
	if p := processOf(cmd); p != nil {
		if err := syscall.Kill(-p.Pid, syscall.SIGKILL); err == nil {
			return nil
		}
	}
	return cmd.Kill()
}

func killProcessGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	if err := syscall.Kill(-proc.Pid, syscall.SIGKILL); err == nil {
		return nil
	}
	return proc.Kill()
}

func processOf(cmd Command) *os.Process {
	switch value := cmd.(type) {
	case execCommand:
		if value.cmd != nil {
			return value.cmd.Process
		}
	case *execCommand:
		if value != nil && value.cmd != nil {
			return value.cmd.Process
		}
	}
	return nil
}
