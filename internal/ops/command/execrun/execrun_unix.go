//go:build unix

package execrun

import (
	"errors"
	"os"
	"syscall"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

// terminateTree asks the tree to exit, escalating to a hard kill when force is
// set or when the graceful SIGTERM cannot be delivered.
func terminateTree(tree *process.ProcTree, force bool) error {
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
