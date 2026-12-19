// Package child manages the lifetime of an ACP subprocess and its descendants.
package child

import (
	"errors"
	"os"
	"os/exec"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

type Command interface {
	Kill() error
	Signal(os.Signal) error
}

type Exec struct{ *exec.Cmd }

func (c Exec) Kill() error                { return c.Process.Kill() }
func (c Exec) Signal(sig os.Signal) error { return c.Process.Signal(sig) }

func Kill(cmd Command) error {
	if c, ok := cmd.(Exec); ok {
		return KillGroup(c.Process)
	}
	return cmd.Kill()
}

func KillGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	tree, err := process.AttachProcTree(proc)
	if err != nil {
		return err
	}
	return errors.Join(tree.Kill(), tree.Close())
}
