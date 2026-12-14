package workflow

import (
	"context"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

const maxGuardNotices = 3

const governancePrefix = "The %s call was blocked by the Endmin workflow: %s. Continue the current stage within its rules."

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
	if event.Type == agent.EventUsage {
		usage, ok := event.Data.(acp.UsageUpdate)
		if !ok || usage.Meta == nil {
			return
		}
		h.driver.OnUsage(h.driverCtx, endmin.UsageEvent{PromptTokens: usage.Meta.PromptTokens, CompletionTokens: usage.Meta.CompletionTokens, ContextWindow: usage.Size})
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
		h.queue.countTool()
	default:
		return
	}
	if call.ToolCallID == "" || h.permissionSeen(call.ToolCallID) {
		return
	}
	if call.Status != acp.ToolStatusInProgress && call.Status != acp.ToolStatusCompleted {
		return
	}
	if call.Kind == acp.ToolKindThink {
		return
	}
	if _, bridge := bridgeCall(call); bridge {
		return
	}
	profile := h.profileFor(event.SessionID)
	if profile != nil {
		if residualAgyTool(call) != "" {
			return
		}
		name, native := nativeAgyTool(call)
		if !native {
			h.log.Debug("workflow: unrecognised tool call", "name", call.Name, "title", call.Title, "kind", call.Kind)
			return
		}
		h.failFallback(event.SessionID, profile, name)
		return
	}
	policy := &StagePolicy{host: h, profile: profile}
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
	h.spawn(h.cancelTurn)
}

func (h *Host) failFallback(sessionID string, profile *agyagent.Profile, tool string) {
	if profile == nil {
		return
	}
	reason := "native tool " + tool
	h.fallbackOnce.Do(func() {
		h.emit(EventAgentFallback, sessionID, AgentFallback{Agent: profile.Name, LogFile: profile.LogFile, Reason: reason})
		h.emitError(sessionID, fmt.Sprintf("%s: %s", agyagent.ErrAgentFallback.Error(), reason))
		h.spawn(h.cancelTurn)
		if h.driverCancel != nil {
			h.driverCancel()
		}
	})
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
