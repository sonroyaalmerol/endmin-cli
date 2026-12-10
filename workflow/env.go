package workflow

import (
	"encoding/hex"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/idgen"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp"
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

var _ mwp.Env = (*Host)(nil)
