//go:build windows

package execrun

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

// terminateTree kills the whole tree. Windows has no SIGTERM equivalent for an
// arbitrary console-less child, so both paths terminate the job.
func terminateTree(tree *process.ProcTree, _ bool) error {
	if tree == nil {
		return nil
	}
	return tree.Kill()
}
