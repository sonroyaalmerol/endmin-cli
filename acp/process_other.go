//go:build !unix

package acp

import (
	"os"
	"os/exec"
)

func setProcAttr(cmd *exec.Cmd) {
}

func killTree(cmd Command) error {
	if cmd == nil {
		return nil
	}
	return cmd.Kill()
}

func killProcessGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	return proc.Kill()
}
