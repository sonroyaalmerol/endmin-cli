package workflow

import (
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/sonroyaalmerol/snry-ai-logic/mwp"
)

func (h *Host) AgentDir() string {
	return h.opts.AgentDir
}

func (h *Host) Now() time.Time {
	return h.now()
}

func (h *Host) NewID() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return hex.EncodeToString([]byte(time.Now().String()))
	}
	return hex.EncodeToString(raw[:])
}

var _ mwp.Env = (*Host)(nil)
