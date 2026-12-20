package process

import (
	"crypto/rand"
	"encoding/hex"
	"os"
)

const markerEnv = "ENDMIN_TOOL_RUN"

func Mark(env []string) ([]string, string) {
	var id [8]byte
	_, _ = rand.Read(id[:])
	marker := hex.EncodeToString(id[:])
	if env == nil {
		env = os.Environ()
	}
	return append(env[:len(env):len(env)], markerEnv+"="+marker), marker
}
