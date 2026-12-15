package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/chat"
)

func applyEvent(c *chat.Chat, ev core.Event) bool {
	data := decode(ev)
	switch ev.Type {
	case eventMessageChunk:
		chunk, ok := data.(textChunkData)
		if !ok {
			return false
		}
		c.AppendAssistant(chunk.Content.Text)
	case eventThoughtChunk:
		chunk, ok := data.(textChunkData)
		if !ok {
			return false
		}
		c.AppendThinking(chunk.Content.Text)
	case eventToolCall, eventToolCallUpdate:
		call, ok := data.(toolCallData)
		if !ok {
			return false
		}
		c.ApplyTool(call, ev.Time)
	case eventPlan:
		plan, ok := data.(planData)
		if !ok {
			return false
		}
		c.ApplyPlan(plan.Entries)
	case eventTurnEnd:
		c.FinishTurn()
	case eventUserMessage:
		value, ok := data.(userMessageData)
		if !ok {
			return false
		}
		if value.Text != "" {
			c.PushUser(value.Text)
		}
	case eventError:
		if value, ok := data.(errorData); ok {
			c.PushNotice("error", value.Message)
		}
	case eventPolicyViolation:
		if value, ok := data.(policyViolationData); ok {
			c.PushNotice("error", policyNotice(value))
		}
	case eventBridgeReject:
		if value, ok := data.(bridgeRejectData); ok {
			c.PushNotice("error", value.Reason)
		}
	case eventAgentFallback:
		if value, ok := data.(agentFallbackData); ok {
			c.PushNotice("warning", agentNotice("agent fallback", value))
		}
	case eventAgentUnverified:
		if value, ok := data.(agentFallbackData); ok {
			c.PushNotice("warning", agentNotice("agent unverified", value))
		}
	case eventUINotify:
		if value, ok := data.(notifyData); ok {
			c.PushNotice(noticeLevel(value.Level), value.Message)
		}
	case eventStageUpdate:
		if value, ok := data.(stageUpdateData); ok && value.Name != "" {
			c.PushBanner(value.Name)
		}
	case eventVerdict:
		if value, ok := data.(verdictData); ok {
			c.PushNotice("info", shortLine(value.Stage, value.Verdict, value.Reason))
		}
	case eventOutputRejected:
		if value, ok := data.(outputRejectedData); ok {
			c.PushNotice("info", shortLine(value.Stage, "output rejected", strings.Join(value.Violations, ", ")))
		}
	case eventOutputAccepted:
		if value, ok := data.(outputAcceptedData); ok {
			c.PushNotice("info", shortLine(value.Stage, value.Outcome, value.Path))
			c.PushAssistant(value.Markdown)
		}
	case eventCheckFinished:
		if value, ok := data.(checkFinishedData); ok {
			c.PushNotice("info", fmt.Sprintf("checks: %d passed, %d failed, %d new", value.Passed, value.Failed, value.New))
		}
	default:
		return false
	}
	return true
}

func noticeLevel(level string) string {
	switch level {
	case "error":
		return "error"
	case "warning", "warn":
		return "warning"
	case "success":
		return "success"
	default:
		return "info"
	}
}

func agentNotice(label string, value agentFallbackData) string {
	text := label
	if value.Agent != "" {
		text += ": " + value.Agent
	}
	if value.Reason != "" {
		text += " — " + value.Reason
	}
	return text
}

func policyNotice(value policyViolationData) string {
	text := "policy violation"
	if title := chat.ToolTitle(value.ToolCall); title != "" {
		text += ": " + title
	}
	if value.Reason != "" {
		text += " — " + value.Reason
	}
	return text
}

func shortLine(stage, label, detail string) string {
	parts := make([]string, 0, 3)
	if stage != "" {
		parts = append(parts, stage)
	}
	if label != "" {
		parts = append(parts, label)
	}
	line := strings.Join(parts, ": ")
	if detail != "" {
		if line == "" {
			line = detail
		} else {
			line += " — " + detail
		}
	}
	return line
}

func (a *ui) notice(level, text string) {
	a.tr.PushNotice(level, text)
}

func (a *ui) events(evs []core.Event) tea.Cmd {
	a.listening = false
	checkpoint := false
	for _, ev := range evs {
		a.handleEvent(ev)
		if checkpointEvent(ev.Type) {
			checkpoint = true
		}
	}
	cmds := make([]tea.Cmd, 0, 3)
	if cmd := a.commitCmd(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if checkpoint {
		a.saveCheckpoint()
	}
	a.showJournalErr()
	if listen := a.rearm(); listen != nil {
		cmds = append(cmds, listen)
	}
	if tick := a.ensureAnim(); tick != nil {
		cmds = append(cmds, tick)
	}
	return tea.Batch(cmds...)
}

func (a *ui) handleEvent(ev core.Event) {
	data := decode(ev)
	a.tr.SetModelContext(a.modelFor(ev.SessionID), a.primary, a.driver)
	if applyEvent(a.tr, ev) {
		a.exitArmed = false
	}
	switch ev.Type {
	case eventMessageChunk, eventThoughtChunk, eventToolCall, eventToolCallUpdate, eventPlan:
		if a.run != nil {
			a.activeRun = true
		}
	}
	switch ev.Type {
	case eventTurnStart:
		if value, ok := data.(turnStartData); ok && value.Model != "" {
			a.applyActiveModel(ev.SessionID, value.Model)
		}
		a.startPend = false
		a.turns++
		// The new turn now carries the loading indicator, so the transition
		// gap closes without a flicker: workStart stays untouched.
		a.clearTransition()
		if a.turns == 1 {
			a.beginTurn()
		}
	case eventQueueUpdate:
		if value, ok := data.(queueData); ok {
			a.applyQueue(value)
		}
	case eventQueueRestored:
		if value, ok := data.(queueData); ok {
			a.restoreQueue(value)
		}
	case eventTurnEnd:
		if a.turns > 0 {
			a.turns--
		}
		a.startPend = false
		if a.turns == 0 {
			a.activeRun = false
			a.endTurn()
		}
	case eventError:
		a.activeRun = false
		a.clearTransition()
	case eventModelUpdate:
		if value, ok := data.(modelUpdateData); ok && value.Model != "" {
			a.applyActiveModel(ev.SessionID, value.Model)
		}
	case eventEffortUpdate:
		if value, ok := data.(effortUpdateData); ok && value.Effort != "" {
			a.effort = value.Effort
		}
	case eventUsage:
		if value, ok := data.(usageData); ok {
			usage := value
			a.usage = &usage
		}
	case eventStageUpdate:
		if value, ok := data.(stageUpdateData); ok && value.Name != "" {
			a.stage = value.Name
		}
	case eventSessionStart:
		if value, ok := data.(sessionStartData); ok && value.Name != "" {
			a.stage = value.Name
		}
	case eventPermissionRequest:
		if value, ok := data.(permissionPromptData); ok {
			a.queuePermission(value)
		}
	case eventPermissionResolved:
		if value, ok := data.(permissionResolvedData); ok {
			a.resolvePermission(value.RequestID)
		}
	case eventUIRequest:
		if value, ok := data.(uiRequestData); ok {
			a.queueUI(value)
		}
		a.activeRun = false
		a.clearTransition()
	case eventTransition:
		value, ok := data.(transitionData)
		if !ok {
			return
		}
		a.clearTransition()
		if value.Active {
			a.transitioning, a.transitionLabel = true, value.Label
		}
	case eventUIStatus:
		if value, ok := data.(statusData); ok {
			if value.Key == "" {
				return
			}
			if value.Text == "" {
				delete(a.statuses, value.Key)
				return
			}
			a.statuses[value.Key] = value.Text
		}
	case eventUIWidget:
		if value, ok := data.(widgetData); ok {
			if value.Key == "" {
				return
			}
			if len(value.Lines) == 0 {
				delete(a.widgets, value.Key)
				return
			}
			a.widgets[value.Key] = append([]string(nil), value.Lines...)
		}
	}
	a.syncWork()
}

func (a *ui) modelFor(sessionID string) string {
	if sessionID != "" {
		if model := a.sessionModels[sessionID]; model != "" {
			return model
		}
	}
	return a.model
}

func (a *ui) applyActiveModel(sessionID, model string) {
	a.model = model
	if sessionID != "" {
		a.sessionModels[sessionID] = model
		a.activeSession = sessionID
	}
	if a.primary == "" && !a.working() {
		a.primary = model
	}
	a.tr.SetModelContext(a.modelFor(sessionID), a.primary, a.driver)
}

func (a *ui) setPrimary(model string) {
	a.model = model
	a.primary = model
	if a.activeSession != "" {
		a.sessionModels[a.activeSession] = model
	}
	a.tr.SetModelContext(model, a.primary, a.driver)
}

type eventMsg struct {
	ev core.Event
}

type eventsMsg struct {
	evs []core.Event
}

const maxEventBatch = 256

func listen(sub *core.Subscription, done <-chan struct{}) tea.Cmd {
	return func() tea.Msg {
		events := make([]core.Event, 0, 8)
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				return runClosedMsg{sub: sub}
			}
			events = append(events, ev)
		case <-done:
			return runClosedMsg{sub: sub}
		}
		for len(events) < maxEventBatch {
			select {
			case ev, ok := <-sub.Events():
				if !ok {
					return eventsMsg{evs: events}
				}
				events = append(events, ev)
			default:
				return eventsMsg{evs: events}
			}
		}
		return eventsMsg{evs: events}
	}
}
