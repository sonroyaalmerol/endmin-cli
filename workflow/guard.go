package workflow

import (
	"context"
	"fmt"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
)

const maxGuardNotices = 3

const governancePrefix = "The %s call was blocked by the MWP workflow: %s. Continue the current stage within its rules."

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
	if event.SessionID != "" && event.SessionID != h.SessionID() {
		return
	}
	var call acp.ToolCallUpdate
	switch event.Type {
	case agent.EventToolCall, agent.EventToolCallUpdate:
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
	if call.Status != acp.ToolStatusInProgress && call.Status != acp.ToolStatusCompleted {
		return
	}
	if _, bridge := bridgeCall(call); bridge {
		return
	}
	policy := &StagePolicy{host: h}
	decision := policy.check(h.driverCtx, call, nil, nil)
	if decision.Verdict != agent.VerdictReject {
		return
	}
	name, _ := canonicalCall(call)
	h.emit(EventPolicyViolation, event.SessionID, PolicyViolation{ToolCall: call, Reason: decision.Reason})
	if h.opts.BypassToolGuard {
		return
	}
	h.queue.setViolation()
	h.blockNotice(event.SessionID, name, decision.Reason)
	h.wg.Go(h.cancelTurn)
}

func (h *Host) blockNotice(sessionID, tool, reason string) {
	notice := fmt.Sprintf(governancePrefix, tool, reason)
	if over := h.queue.guardBlocked(notice); over {
		h.emitError(sessionID, fmt.Sprintf("workflow: tool guard stopped re-prompting after %d blocked calls", maxGuardNotices))
	}
}

func (h *Host) reviewGuard(violation bool) {
	h.queue.reviewGuard(violation)
}

func (h *Host) enqueueNotice(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	notice := h.queue.takeNotice()
	if notice == "" {
		return
	}
	h.enqueue(queueItem{text: notice, governance: true})
}

func (h *Host) hasPendingPrompt() bool {
	return h.queue.hasPendingPrompt()
}

func (h *Host) governanceNotices() []string {
	return h.queue.notices()
}
