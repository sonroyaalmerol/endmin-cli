// Package leftovers marks a command's processes and ends those it leaves running.
package leftovers

import (
	"crypto/rand"
	"os"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process/memory"
)

const markerEnv = "ENDMIN_TOOL_RUN"

func Mark(env []string) ([]string, string) {
	marker := rand.Text()
	if env == nil {
		env = os.Environ()
	}
	env = memory.BuildJobs(env)
	return append(env[:len(env):len(env)], markerEnv+"="+marker), marker
}
