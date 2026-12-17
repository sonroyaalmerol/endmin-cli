package tui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/cborx"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"

	tea "charm.land/bubbletea/v2"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func applyEvent(c *Chat, ev core.Event) bool {
	return applyDecoded(c, ev, decode(ev))
}

// applyDecoded applies an event whose data is decoded already.
func applyDecoded(c *Chat, ev core.Event, data any) bool {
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
	case eventWorkerActivity:
		activity, ok := data.(workerActivityData)
		if !ok {
			return false
		}
		c.ApplyWorker(activity, ev.Time)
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
	if title := ToolTitle(value.ToolCall); title != "" {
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
	cmds := make([]tea.Cmd, 0, 4)
	if cmd := a.commitCmd(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	turnEnded := slices.ContainsFunc(evs, func(ev core.Event) bool { return ev.Type == eventTurnEnd })
	if cmd := a.refreshQuota(turnEnded, false); cmd != nil {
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
	cmds = append(cmds, a.imageCmds...)
	a.imageCmds = nil
	return tea.Batch(cmds...)
}

func (a *ui) handleEvent(ev core.Event) {
	data := decode(ev)
	a.tr.SetModelContext(a.modelFor(ev.SessionID), a.primary)
	if applyDecoded(a.tr, ev, data) {
		a.exitArmed = false
	}
	if value, ok := data.(core.ToolImagesData); ok && ev.Type == eventToolImages {
		a.imageCmds = append(a.imageCmds, a.showAttached(a.toolAttachments(value)))
	}
	if value, ok := data.(userMessageData); ok && ev.Type == eventUserMessage {
		if list, ok := a.sent[value.Text]; ok {
			delete(a.sent, value.Text)
			a.imageCmds = append(a.imageCmds, a.showAttached(list))
		}
	}
	switch ev.Type {
	case eventWorkerActivity:
		if value, ok := data.(workerActivityData); ok && value.Model != "" {
			a.workerModel = value.Model
		}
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
			a.endTurn()
		}
	case eventError:
		a.clearTransition()
	case eventModelUpdate:
		if value, ok := data.(modelUpdateData); ok && value.Model != "" {
			a.applyActiveModel(ev.SessionID, value.Model)
		}
	case eventEffortUpdate:
		if value, ok := data.(effortUpdateData); ok && value.Effort != "" {
			a.effort = value.Effort
		}
	case eventWorkflowUpdate:
		if value, ok := data.(workflowUpdateData); ok && value.Name != "" {
			a.applyWorkflow(value)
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
	case eventUIResolved:
		if value, ok := data.(uiResolvedData); ok {
			a.dropUI(value.RequestID)
		}
	case eventUIRequest:
		if value, ok := data.(uiRequestData); ok {
			a.queueUI(value)
		}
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
	a.tr.SetModelContext(a.modelFor(sessionID), a.primary)
}

func (a *ui) setPrimary(model string) {
	a.model = model
	a.primary = model
	if a.activeSession != "" {
		a.sessionModels[a.activeSession] = model
	}
	a.tr.SetModelContext(model, a.primary)
}

type eventMsg struct {
	ev core.Event
}

type eventsMsg struct {
	evs []core.Event
}

const maxEventBatch = 256

func listen(sub Stream, done <-chan struct{}) tea.Cmd {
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

const (
	eventTurnStart          = "turn_start"
	eventQueueUpdate        = "queue_update"
	eventQueueRestored      = "queue_restored"
	eventUserMessage        = "user_message"
	eventTurnEnd            = "turn_end"
	eventMessageChunk       = "message_chunk"
	eventThoughtChunk       = "thought_chunk"
	eventToolCall           = "tool_call"
	eventToolCallUpdate     = "tool_call_update"
	eventWorkerActivity     = "worker_activity"
	eventToolImages         = "tool_images"
	eventPlan               = "plan"
	eventModeUpdate         = "mode_update"
	eventUsage              = "usage"
	eventCacheState         = "cache_state"
	eventPermissionRequest  = "permission_request"
	eventPermissionResolved = "permission_resolved"
	eventError              = "error"
	eventStageUpdate        = "stage_update"
	eventWorkflowUpdate     = "workflow_update"
	eventModelUpdate        = "model_update"
	eventEffortUpdate       = "effort_update"
	eventToolsUpdate        = "tools_update"
	eventPolicyViolation    = "policy_violation"
	eventAgentFallback      = "agent_fallback"
	eventAgentUnverified    = "agent_unverified"
	eventBridgeReject       = "bridge_reject"
	eventUINotify           = "ui_notify"
	eventUIStatus           = "ui_status"
	eventUIWidget           = "ui_widget"
	eventUIRequest          = "ui_request"
	eventUIResolved         = "ui_resolved"
	eventCheckStarted       = "check_started"
	eventCheckFinished      = "check_finished"
	eventVerdict            = "verdict"
	eventOutputRejected     = "output_rejected"
	eventOutputAccepted     = "output_accepted"
	eventEvidenceReport     = "evidence_report"
	eventTransition         = "transition"
	eventSessionStart       = "session_start"
	eventSessionUpdate      = "session_update"
)

type turnStartData struct {
	Cwd   string `json:"cwd"`
	Mode  string `json:"mode"`
	Model string `json:"model"`
}

type turnEndData struct {
	StopReason   string `json:"stopReason"`
	ErrorMessage string `json:"errorMessage"`
}

type queueData = core.Queue

type userMessageData struct {
	Text string `json:"text"`
	Kind string `json:"kind"`
}

type contentBlockData = ContentBlock

type toolCallData = ToolCall

type textChunkData struct {
	Content contentBlockData `json:"content"`
}

type permissionOptionData struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type permissionPromptData struct {
	RequestID string                 `json:"requestId"`
	SessionID string                 `json:"sessionId"`
	ToolCall  toolCallData           `json:"toolCall"`
	Options   []permissionOptionData `json:"options"`
}

type permissionResolvedData struct {
	RequestID string `json:"requestId"`
	SessionID string `json:"sessionId"`
	OptionID  string `json:"optionId"`
	Kind      string `json:"kind"`
	Cancelled bool   `json:"cancelled"`
}

type errorData struct {
	Message string `json:"message"`
}

type planEntryData = PlanEntry

type planData struct {
	Entries []planEntryData `json:"entries"`
}

type modeUpdateData struct {
	ModeID string `json:"modeId"`
}

type stageUpdateData struct {
	Stage int    `json:"stage"`
	Name  string `json:"name"`
	Live  bool   `json:"live"`
}

type sessionStartData struct {
	Stage int    `json:"stage"`
	Name  string `json:"name"`
	Live  bool   `json:"live"`
}

type sessionUpdateData struct {
	Kind   string          `json:"kind"`
	Update json.RawMessage `json:"update"`
}

type modelUpdateData struct {
	Model string `json:"model"`
}

type effortUpdateData struct {
	Effort string `json:"effort"`
}

type toolsUpdateData struct {
	Tools []string `json:"tools"`
}

type policyViolationData struct {
	ToolCall toolCallData `json:"toolCall"`
	Reason   string       `json:"reason"`
}

type agentFallbackData struct {
	Agent   string `json:"agent"`
	LogFile string `json:"logFile"`
	Reason  string `json:"reason"`
}

type bridgeRejectData struct {
	Reason string `json:"reason"`
}

type notifyData struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

type statusData struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

// workerActivityData is one live step of a worker run.
type workerActivityData struct {
	Worker  string `json:"worker"`
	Label   string `json:"label"`
	Model   string `json:"model"`
	Done    bool   `json:"done"`
	Summary string `json:"summary"`
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Text    string `json:"text"`
	Failed  bool   `json:"failed"`
}

type widgetData struct {
	Key   string   `json:"key"`
	Lines []string `json:"lines"`
}

// uiResolvedData takes a question back that nobody answered.
type uiResolvedData struct {
	RequestID string `json:"requestId"`
}

type uiRequestData struct {
	RequestID string   `json:"requestId"`
	Kind      string   `json:"kind"`
	Title     string   `json:"title"`
	Options   []string `json:"options"`
	Content   string   `json:"content"`
	// Other says the user may type an answer instead of picking an option.
	Other bool `json:"other,omitempty"`
}

type checkStartedData struct {
	Run    string   `json:"run"`
	Stage  string   `json:"stage"`
	Checks []string `json:"checks"`
	Scope  string   `json:"scope"`
}

type checkFinishedData struct {
	ID      string `json:"id"`
	Passed  int    `json:"passed"`
	Failed  int    `json:"failed"`
	New     int    `json:"new"`
	Unknown int    `json:"unknown"`
	Fixed   int    `json:"fixed"`
	Flaky   int    `json:"flaky"`
}

type verdictData struct {
	Stage   string `json:"stage"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

type outputRejectedData struct {
	Stage      string   `json:"stage"`
	Violations []string `json:"violations"`
}

type outputAcceptedData struct {
	Stage    string `json:"stage"`
	Path     string `json:"path"`
	Outcome  string `json:"outcome"`
	Markdown string `json:"markdown,omitempty"`
}

type evidenceReportData struct {
	Stage      string   `json:"stage"`
	Unverified []string `json:"unverified"`
	Reasons    []string `json:"reasons"`
}

// transitionData mirrors the engine's stage handover announcement: Active marks
// the gap between turns and Label names the stage the workflow moves toward.
type transitionData struct {
	Active bool   `json:"active"`
	Label  string `json:"label"`
}

type rawEventData struct {
	Type string
	Raw  string
}

func decode(ev core.Event) any {
	if ev.Data == nil {
		return nil
	}
	// In-process events carry Go values: the ones that come with every token
	// are converted as they are, not through JSON.
	if chunk, ok := ev.Data.(agent.TextChunk); ok && (ev.Type == eventMessageChunk || ev.Type == eventThoughtChunk) {
		return textChunkData{Content: ContentBlock{Type: chunk.Content.Type, Text: chunk.Content.Text}}
	}
	// Events from a daemon carry their data as CBOR, decoded here straight
	// into the types below.
	raw, unmarshal := []byte(nil), json.Unmarshal
	fallback := rawEventData{Type: ev.Type}
	if encoded, ok := ev.Data.(wire.Raw); ok {
		raw, unmarshal = encoded, wire.Unmarshal
		if text, err := cborx.Diagnose(encoded); err == nil {
			fallback.Raw = text
		}
	} else {
		var err error
		if raw, err = json.Marshal(ev.Data); err != nil {
			return rawEventData{Type: ev.Type, Raw: err.Error()}
		}
		fallback.Raw = string(raw)
	}
	switch ev.Type {
	case eventTurnStart:
		return decodeInto[turnStartData](raw, unmarshal, fallback)
	case eventTurnEnd:
		return decodeInto[turnEndData](raw, unmarshal, fallback)
	case eventQueueUpdate, eventQueueRestored:
		return decodeInto[queueData](raw, unmarshal, fallback)
	case eventUserMessage:
		return decodeInto[userMessageData](raw, unmarshal, fallback)
	case eventToolImages:
		return decodeInto[core.ToolImagesData](raw, unmarshal, fallback)
	case eventMessageChunk, eventThoughtChunk:
		return decodeInto[textChunkData](raw, unmarshal, fallback)
	case eventToolCall, eventToolCallUpdate:
		return decodeInto[toolCallData](raw, unmarshal, fallback)
	case eventPermissionRequest:
		return decodeInto[permissionPromptData](raw, unmarshal, fallback)
	case eventPermissionResolved:
		return decodeInto[permissionResolvedData](raw, unmarshal, fallback)
	case eventError:
		return decodeInto[errorData](raw, unmarshal, fallback)
	case eventPlan:
		return decodeInto[planData](raw, unmarshal, fallback)
	case eventModeUpdate:
		return decodeInto[modeUpdateData](raw, unmarshal, fallback)
	case eventStageUpdate:
		return decodeInto[stageUpdateData](raw, unmarshal, fallback)
	case eventWorkflowUpdate:
		return decodeInto[workflowUpdateData](raw, unmarshal, fallback)
	case eventSessionStart:
		return decodeInto[sessionStartData](raw, unmarshal, fallback)
	case eventSessionUpdate:
		return decodeInto[sessionUpdateData](raw, unmarshal, fallback)
	case eventModelUpdate:
		return decodeInto[modelUpdateData](raw, unmarshal, fallback)
	case eventEffortUpdate:
		return decodeInto[effortUpdateData](raw, unmarshal, fallback)
	case eventToolsUpdate:
		return decodeInto[toolsUpdateData](raw, unmarshal, fallback)
	case eventPolicyViolation:
		return decodeInto[policyViolationData](raw, unmarshal, fallback)
	case eventAgentFallback, eventAgentUnverified:
		return decodeInto[agentFallbackData](raw, unmarshal, fallback)
	case eventBridgeReject:
		return decodeInto[bridgeRejectData](raw, unmarshal, fallback)
	case eventUINotify:
		return decodeInto[notifyData](raw, unmarshal, fallback)
	case eventUIStatus:
		return decodeInto[statusData](raw, unmarshal, fallback)
	case eventUIWidget:
		return decodeInto[widgetData](raw, unmarshal, fallback)
	case eventWorkerActivity:
		return decodeInto[workerActivityData](raw, unmarshal, fallback)
	case eventUIResolved:
		return decodeInto[uiResolvedData](raw, unmarshal, fallback)
	case eventUIRequest:
		return decodeInto[uiRequestData](raw, unmarshal, fallback)
	case eventCheckStarted:
		return decodeInto[checkStartedData](raw, unmarshal, fallback)
	case eventCheckFinished:
		return decodeInto[checkFinishedData](raw, unmarshal, fallback)
	case eventVerdict:
		return decodeInto[verdictData](raw, unmarshal, fallback)
	case eventOutputRejected:
		return decodeInto[outputRejectedData](raw, unmarshal, fallback)
	case eventOutputAccepted:
		return decodeInto[outputAcceptedData](raw, unmarshal, fallback)
	case eventEvidenceReport:
		return decodeInto[evidenceReportData](raw, unmarshal, fallback)
	case eventTransition:
		return decodeInto[transitionData](raw, unmarshal, fallback)
	}
	return fallback
}

func decodeInto[T any](raw []byte, unmarshal func([]byte, any) error, fallback rawEventData) any {
	var out T
	if err := unmarshal(raw, &out); err != nil {
		return fallback
	}
	return out
}
