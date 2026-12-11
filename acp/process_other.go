//go:build !unix

package acp

import "os/exec"

func setProcAttr(cmd *exec.Cmd) {
}

func killTree(cmd Command) error {
	if cmd == nil {
		return nil
	}
	return cmd.Kill()
}
