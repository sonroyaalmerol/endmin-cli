//go:build windows

package execrun

import (
	"os"
	"os/exec"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

// prepareCmd puts cmd in its own process group so a console control event can
// be aimed at the tree instead of the whole console.
func prepareCmd(cmd *exec.Cmd) {
	process.PrepareCmd(cmd)
}

// attachTree binds the started command to a job object so every descendant is
// torn down with it.
func attachTree(proc *os.Process) *process.ProcTree {
	tree, err := process.AttachProcTree(proc)
	if err != nil {
		return nil
	}
	return tree
}

// terminateTree kills the whole tree. Windows has no SIGTERM equivalent for an
// arbitrary console-less child, so both paths terminate the job.
func terminateTree(tree *process.ProcTree, _ bool) error {
	if tree == nil {
		return nil
	}
	return tree.Kill()
}
