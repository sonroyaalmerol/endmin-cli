//go:build !unix && !windows

package execrun

import (
	"os"
	"os/exec"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

// prepareCmd is a no-op: this platform has no process groups.
func prepareCmd(*exec.Cmd) {}

// attachTree exposes the started command as a killable process tree.
func attachTree(proc *os.Process) *process.ProcTree {
	tree, err := process.AttachProcTree(proc)
	if err != nil {
		return nil
	}
	return tree
}

// terminateTree kills the tree; this platform cannot signal gracefully.
func terminateTree(tree *process.ProcTree, _ bool) error {
	if tree == nil {
		return nil
	}
	return tree.Kill()
}
