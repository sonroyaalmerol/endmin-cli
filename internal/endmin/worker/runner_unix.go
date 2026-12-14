//go:build unix

package worker

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/sonroyaalmerol/endmin-cli/internal/proctree"
)

// prepareCmd makes cmd the leader of a new process group so a timeout can
// signal every descendant along with the command itself.
func prepareCmd(cmd *exec.Cmd) {
	proctree.Prepare(cmd)
}

// attachTree exposes the started command as a killable process tree.
func attachTree(proc *os.Process) *proctree.Tree {
	tree, err := proctree.Attach(proc)
	if err != nil {
		return nil
	}
	return tree
}

// terminateTree asks the tree to exit, escalating to a hard kill when force is
// set or when the graceful SIGTERM cannot be delivered.
func terminateTree(tree *proctree.Tree, force bool) error {
	if tree == nil {
		return nil
	}
	if !force {
		err := tree.Signal(syscall.SIGTERM)
		if err == nil || errors.Is(err, os.ErrProcessDone) {
			return nil
		}
	}
	return tree.Kill()
}
