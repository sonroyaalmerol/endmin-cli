//go:build !unix && !windows

package worker

import (
	"os"
	"os/exec"

	"github.com/sonroyaalmerol/endmin-cli/internal/proctree"
)

// prepareCmd is a no-op: this platform has no process groups.
func prepareCmd(*exec.Cmd) {}

// attachTree exposes the started command as a killable process tree.
func attachTree(proc *os.Process) *proctree.Tree {
	tree, err := proctree.Attach(proc)
	if err != nil {
		return nil
	}
	return tree
}

// terminateTree kills the tree; this platform cannot signal gracefully.
func terminateTree(tree *proctree.Tree, _ bool) error {
	if tree == nil {
		return nil
	}
	return tree.Kill()
}
