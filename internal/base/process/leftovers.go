package process

import (
	"crypto/rand"
	"os"
)

const markerEnv = "ENDMIN_TOOL_RUN"

func Mark(env []string) ([]string, string) {
	marker := rand.Text()
	if env == nil {
		env = os.Environ()
	}
	env = buildJobs(env)
	return append(env[:len(env):len(env)], markerEnv+"="+marker), marker
}
