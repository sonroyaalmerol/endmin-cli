//go:build !unix && !windows

package execrun

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"os"
	"os/exec"
)

// prepareCmd is a no-op: this platform has no process groups.
func prepareCmd(*exec.Cmd) {}

// attachTree exposes the started command as a killable process tree.
func attachTree(proc *os.Process) *base.ProcTree {
	tree, err := base.AttachProcTree(proc)
	if err != nil {
		return nil
	}
	return tree
}

// terminateTree kills the tree; this platform cannot signal gracefully.
func terminateTree(tree *base.ProcTree, _ bool) error {
	if tree == nil {
		return nil
	}
	return tree.Kill()
}
