package workflow

import (
	"encoding/hex"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/idgen"
)

func (h *Host) AgentDir() string {
	return h.opts.AgentDir
}

func (h *Host) Now() time.Time {
	return h.now()
}

func (h *Host) NewID() string {
	id, err := idgen.RandomHex(8)
	if err != nil {
		return hex.EncodeToString([]byte(time.Now().String()))
	}
	return id
}
