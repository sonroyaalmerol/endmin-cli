package core

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/memory/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// openHindsight opens the learned tool-call rules of the host's repository. It
// is independent of memory, so it opens even when memory.db could not.
func (h *Host) openHindsight() {
	if h.opts.AgentDir == "" {
		return
	}
	e, err := hindsight.Open(h.opts.AgentDir, h.memRepo.ID)
	if err != nil {
		h.log.Warn("workflow: open hindsight rules; learned tool-call rules are unavailable", "error", err)
		return
	}
	h.hind = e
}

// hindsightEngine is the hindsight engine while the model config leaves it on,
// or nil when it could not open or the operator turned it off.
func (h *Host) hindsightEngine() *hindsight.Engine {
	if h.hind == nil || h.models().HindsightConfig().Mode == spec.GateOff {
		return nil
	}
	return h.hind
}
