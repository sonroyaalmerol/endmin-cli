package workflow

import (
	"context"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
)

func (h *Host) watch(sub *agent.Subscription) {
	for {
		select {
		case event, ok := <-sub.Events():
			if !ok {
				return
			}
			h.observe(event)
		case <-h.driverCtx.Done():
			return
		}
	}
}

func (h *Host) observe(event agent.Event) {
	var call acp.ToolCallUpdate
	switch event.Type {
	case agent.EventToolCall:
		value, ok := event.Data.(acp.ToolCall)
		if !ok {
			return
		}
		call = acp.ToolCallUpdate(value)
	case agent.EventToolCallUpdate:
		value, ok := event.Data.(acp.ToolCallUpdate)
		if !ok {
			return
		}
		call = value
	default:
		return
	}
	if call.ToolCallID == "" || h.permissionSeen(call.ToolCallID) {
		return
	}
	policy := &StagePolicy{host: h}
	decision := policy.check(context.Background(), call, nil, nil)
	if decision.Verdict != agent.VerdictReject {
		return
	}
	h.emit("policy_violation", event.SessionID, PolicyViolation{ToolCall: call, Reason: decision.Reason})
	if h.opts.BypassToolGuard {
		return
	}
	h.setViolation()
	go h.cancelTurn()
}
