//go:build !unix && !windows

package execrun

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

// terminateTree kills the tree; this platform cannot signal gracefully.
func terminateTree(tree *process.ProcTree, _ bool) error {
	if tree == nil {
		return nil
	}
	return tree.Kill()
}
