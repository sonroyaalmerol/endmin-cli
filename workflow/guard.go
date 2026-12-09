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
	if call.Status != acp.ToolStatusInProgress && call.Status != acp.ToolStatusCompleted {
		return
	}
	if _, bridge := bridgeCall(call); bridge {
		return
	}
	policy := &StagePolicy{host: h}
	decision := policy.check(context.Background(), call, nil, nil)
	if decision.Verdict != agent.VerdictReject {
		return
	}
	name, _ := canonicalCall(call)
	h.emit("policy_violation", event.SessionID, PolicyViolation{ToolCall: call, Reason: decision.Reason})
	if h.opts.BypassToolGuard {
		return
	}
	h.setViolation()
	h.blockNotice(event.SessionID, name, decision.Reason)
	go h.cancelTurn()
}

func (h *Host) blockNotice(sessionID, tool, reason string) {
	notice := fmt.Sprintf(governancePrefix, tool, reason)
	h.mu.Lock()
	h.guardHits++
	over := h.guardHits > maxGuardNotices
	if !over {
		h.notice = notice
	}
	h.mu.Unlock()
	if over {
		h.emit("error", sessionID, errorData{Message: fmt.Sprintf("workflow: tool guard stopped re-prompting after %d blocked calls", maxGuardNotices)})
	}
}

func (h *Host) reviewGuard(violation bool) {
	h.mu.Lock()
	if !violation {
		h.guardHits = 0
		h.notice = ""
	}
	h.mu.Unlock()
}

func (h *Host) enqueueNotice(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	h.mu.Lock()
	notice := h.notice
	h.notice = ""
	if notice != "" {
		h.governance = append(h.governance, notice)
	}
	h.mu.Unlock()
	if notice == "" {
		return
	}
	h.enqueue(queueItem{text: notice, governance: true})
}

func (h *Host) hasPendingPrompt() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, item := range h.queue {
		if item.command == "" {
			return true
		}
	}
	return false
}

func (h *Host) governanceNotices() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.governance...)
}
