//go:build windows

package worker

import (
	"os"
	"os/exec"

	"github.com/sonroyaalmerol/endmin-cli/internal/proctree"
)

// prepareCmd puts cmd in its own process group so a console control event can
// be aimed at the tree instead of the whole console.
func prepareCmd(cmd *exec.Cmd) {
	proctree.Prepare(cmd)
}

// attachTree binds the started command to a job object so every descendant is
// torn down with it.
func attachTree(proc *os.Process) *proctree.Tree {
	tree, err := proctree.Attach(proc)
	if err != nil {
		return nil
	}
	return tree
}

// terminateTree kills the whole tree. Windows has no SIGTERM equivalent for an
// arbitrary console-less child, so both paths terminate the job.
func terminateTree(tree *proctree.Tree, _ bool) error {
	if tree == nil {
		return nil
	}
	return tree.Kill()
}
