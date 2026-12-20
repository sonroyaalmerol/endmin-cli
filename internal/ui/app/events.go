package app

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/chatlog"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/toolview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// applyDecoded applies an event whose data is decoded already.
func applyDecoded(c *Log, ev core.Event, data any) bool {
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
	if title := toolview.ToolTitle(value.ToolCall); title != "" {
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

func (a *App) notice(level, text string) {
	a.tr.PushNotice(level, text)
}

func (a *App) events(evs []core.Event) Cmd {
	a.listening = false
	a.tr.SetPrimary(a.modelStatus().Primary)
	for _, ev := range evs {
		a.handleEvent(ev)
	}
	cmds := make([]Cmd, 0, 4)
	turnEnded := slices.ContainsFunc(evs, func(ev core.Event) bool { return ev.Type == eventTurnEnd })
	if cmd := a.refreshQuota(turnEnded, false); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if turnEnded {
		// The turn may have checked out another branch.
		cmds = append(cmds, a.readBranch(true))
	}
	if listen := a.rearm(); listen != nil {
		cmds = append(cmds, listen)
	}
	return Batch(cmds...)
}

func (a *App) handleEvent(ev core.Event) {
	payload := decode(ev)
	a.tr.SetModel(a.modelFor(ev.SessionID))
	applyDecoded(a.tr, ev, payload)
	if value, ok := payload.(core.ToolImagesData); ok && ev.Type == eventToolImages {
		for _, sent := range value.Images {
			if img, err := llm.DecodeImage(sent.MediaType, sent.Data); err == nil {
				a.tr.PushNode(view.Node{Kind: view.Image, Label: "from " + value.Tool, Lang: img.MediaType, Data: img.Data})
			}
		}
	}
	switch ev.Type {
	case eventTurnStart:
		if value, ok := payload.(turnStartData); ok && value.Model != "" {
			a.applyActiveModel(ev.SessionID, value.Model)
		}
		a.startPend = false
		a.turns++
		// The new turn now carries the loading indicator, so the transition
		// gap closes without a flicker: workStart stays untouched.
		a.clearTransition()
	case eventQueueUpdate:
		if value, ok := payload.(queueData); ok {
			a.applyQueue(value)
		}
	case eventQueueRestored:
		if value, ok := payload.(queueData); ok {
			a.restoreQueue(value)
		}
	case eventTurnEnd:
		if a.turns > 0 {
			a.turns--
		}
		a.startPend = false
	case eventError:
		a.clearTransition()
	case eventModelUpdate:
		if value, ok := payload.(modelUpdateData); ok && value.Model != "" {
			a.applyActiveModel(ev.SessionID, value.Model)
		}
	case eventAccountUpdate:
		if value, ok := payload.(accountUpdateData); ok && value.Provider != "" && value.Reason != "" {
			a.notice(levelInfo, fmt.Sprintf("switched %s account %s → %s: %s", value.Provider, value.From, value.Account, value.Reason))
		}
	case eventWorkflowUpdate:
		if value, ok := payload.(workflowUpdateData); ok && value.Name != "" {
			a.applyWorkflow(value)
		}
	case eventPermissionRequest:
		if value, ok := payload.(permissionPromptData); ok {
			a.queuePermission(value)
		}
	case eventPermissionResolved:
		if value, ok := payload.(permissionResolvedData); ok {
			a.resolvePermission(value.RequestID)
		}
	case eventUIResolved:
		if value, ok := payload.(uiResolvedData); ok {
			a.dropUI(value.RequestID)
		}
	case eventUIRequest:
		if value, ok := payload.(uiRequestData); ok {
			a.queueUI(value)
		}
		a.clearTransition()
	case eventTransition:
		value, ok := payload.(transitionData)
		if !ok {
			return
		}
		a.clearTransition()
		if value.Active {
			a.transitioning, a.transitionLabel = true, value.Label
		}
	case eventUIStatus:
		if value, ok := payload.(statusData); ok {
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
		if value, ok := payload.(widgetData); ok {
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

// modelFor is the model that wrote what a session sent last, so the log can
// say who wrote each part. It is history, not which model is on now.
func (a *App) modelFor(sessionID string) string {
	if sessionID != "" {
		if model := a.logModels[sessionID]; model != "" {
			return model
		}
	}
	return a.logModel
}

func (a *App) applyActiveModel(sessionID, model string) {
	a.logModel = model
	if sessionID != "" {
		a.logModels[sessionID] = model
		a.activeSession = sessionID
	}
	a.tr.SetModel(a.modelFor(sessionID))
}

type eventsMsg struct {
	evs []core.Event
}

const maxEventBatch = 256

func listen(sub Stream, done <-chan struct{}) Cmd {
	return func() Msg {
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
	eventUserImages         = "user_images"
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
	eventAccountUpdate      = "account_update"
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

type contentBlockData = toolview.ContentBlock

type toolCallData = toolview.ToolCall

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

type planEntryData = toolview.PlanEntry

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

type accountUpdateData struct {
	Provider string `json:"provider"`
	Account  string `json:"account"`
	From     string `json:"from,omitempty"`
	Reason   string `json:"reason,omitempty"`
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

type workerActivityData = chatlog.WorkerActivity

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
	// Cursor is the option to start on.
	Cursor string `json:"cursor,omitempty"`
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
	switch data := ev.Data.(type) {
	case agent.TextChunk:
		if ev.Type == eventMessageChunk || ev.Type == eventThoughtChunk {
			return textChunkData{Content: toolview.ContentBlock{Type: data.Content.Type, Text: data.Content.Text}}
		}
	case agent.TurnStart:
		if ev.Type == eventTurnStart {
			return turnStartData{Cwd: data.Cwd, Mode: data.Mode, Model: data.Model}
		}
	case agent.TurnEnd:
		if ev.Type == eventTurnEnd {
			return turnEndData{StopReason: string(data.StopReason), ErrorMessage: data.ErrorMessage}
		}
	case agent.ModeUpdate:
		if ev.Type == eventModeUpdate {
			return modeUpdateData{ModeID: data.ModeID}
		}
	case agent.ErrorData:
		if ev.Type == eventError {
			return errorData{Message: data.Message}
		}
	case core.ErrorData:
		if ev.Type == eventError {
			return errorData{Message: data.Message}
		}
	case agent.SessionUpdateData:
		if ev.Type == eventSessionUpdate && len(data.Update) > 0 {
			return sessionUpdateData{Kind: data.Kind, Update: append(json.RawMessage(nil), data.Update...)}
		}
	case agent.PermissionPrompt:
		if ev.Type == eventPermissionRequest {
			out := permissionPromptData{
				RequestID: data.RequestID,
				SessionID: data.SessionID,
				ToolCall:  convertToolCall(data.ToolCall),
			}
			if data.Options != nil {
				out.Options = make([]permissionOptionData, len(data.Options))
				for i, option := range data.Options {
					out.Options[i] = permissionOptionData{OptionID: option.OptionID, Name: option.Name, Kind: option.Kind}
				}
			}
			return out
		}
	case agent.PermissionResolved:
		if ev.Type == eventPermissionResolved {
			return permissionResolvedData{
				RequestID: data.RequestID,
				SessionID: data.SessionID,
				OptionID:  data.OptionID,
				Kind:      data.Kind,
				Cancelled: data.Cancelled,
			}
		}
	case acp.ToolCallUpdate:
		if ev.Type == eventToolCall || ev.Type == eventToolCallUpdate {
			return convertToolCall(data)
		}
	case acp.Plan:
		if ev.Type == eventPlan {
			out := planData{}
			if data.Entries != nil {
				out.Entries = make([]planEntryData, len(data.Entries))
				for i, entry := range data.Entries {
					out.Entries[i] = planEntryData{Content: entry.Content, Priority: entry.Priority, Status: entry.Status}
				}
			}
			return out
		}
	case core.AccountUpdate:
		if ev.Type == eventAccountUpdate {
			return accountUpdateData{
				Provider: data.Provider,
				Account:  data.Account,
				From:     data.From,
				Reason:   data.Reason,
			}
		}
	case core.UserMessageData:
		if ev.Type == eventUserMessage {
			return userMessageData{Text: data.Text, Kind: data.Kind}
		}
	case core.WorkflowInfo:
		if ev.Type == eventWorkflowUpdate {
			return workflowUpdateData(data)
		}
	case core.AgentFallback:
		if ev.Type == eventAgentFallback || ev.Type == eventAgentUnverified {
			return agentFallbackData{Agent: data.Agent, LogFile: data.LogFile, Reason: data.Reason}
		}
	case core.PolicyViolation:
		if ev.Type == eventPolicyViolation {
			return policyViolationData{ToolCall: convertToolCall(data.ToolCall), Reason: data.Reason}
		}
	case core.ToolImagesData:
		if ev.Type == eventToolImages {
			return data
		}
	case core.UserImagesData:
		if ev.Type == eventUserImages {
			return data
		}
	case coding.CheckStartedData:
		if ev.Type == eventCheckStarted {
			return checkStartedData{Run: data.Run, Stage: data.Stage, Checks: data.Checks, Scope: data.Scope}
		}
	case coding.CheckFinishedData:
		if ev.Type == eventCheckFinished {
			return checkFinishedData{
				ID:      data.ID,
				Passed:  data.Passed,
				Failed:  data.Failed,
				New:     data.New,
				Unknown: data.Unknown,
				Fixed:   data.Fixed,
				Flaky:   data.Flaky,
			}
		}
	case coding.VerdictData:
		if ev.Type == eventVerdict {
			return verdictData{Stage: data.Stage, Verdict: data.Verdict, Reason: data.Reason}
		}
	case coding.OutputRejectedData:
		if ev.Type == eventOutputRejected {
			return outputRejectedData{Stage: data.Stage, Violations: data.Violations}
		}
	case coding.OutputAcceptedData:
		if ev.Type == eventOutputAccepted {
			return outputAcceptedData{
				Stage:    data.Stage,
				Path:     data.Path,
				Outcome:  data.Outcome,
				Markdown: data.Markdown,
			}
		}
	case coding.EvidenceReportData:
		if ev.Type == eventEvidenceReport {
			out := evidenceReportData{Stage: data.Stage}
			if len(data.Unverified) > 0 {
				out.Unverified = data.Unverified
			}
			if len(data.Reasons) > 0 {
				out.Reasons = data.Reasons
			}
			return out
		}
	case coding.TransitionData:
		if ev.Type == eventTransition {
			return transitionData{Active: data.Active, Label: data.Label}
		}
	}
	raw, err := base.Marshal(ev.Data)
	if err != nil {
		return rawEventData{Type: ev.Type, Raw: err.Error()}
	}
	fallback := rawEventData{Type: ev.Type, Raw: borrow.Own(raw)}
	switch ev.Type {
	case eventTurnStart:
		return decodeInto[turnStartData](raw, fallback)
	case eventTurnEnd:
		return decodeInto[turnEndData](raw, fallback)
	case eventQueueUpdate, eventQueueRestored:
		return decodeInto[queueData](raw, fallback)
	case eventUserMessage:
		return decodeInto[userMessageData](raw, fallback)
	case eventToolImages:
		return decodeInto[core.ToolImagesData](raw, fallback)
	case eventUserImages:
		return decodeInto[core.UserImagesData](raw, fallback)
	case eventMessageChunk, eventThoughtChunk:
		return decodeInto[textChunkData](raw, fallback)
	case eventToolCall, eventToolCallUpdate:
		return decodeInto[toolCallData](raw, fallback)
	case eventPermissionRequest:
		return decodeInto[permissionPromptData](raw, fallback)
	case eventPermissionResolved:
		return decodeInto[permissionResolvedData](raw, fallback)
	case eventError:
		return decodeInto[errorData](raw, fallback)
	case eventPlan:
		return decodeInto[planData](raw, fallback)
	case eventModeUpdate:
		return decodeInto[modeUpdateData](raw, fallback)
	case eventStageUpdate:
		return decodeInto[stageUpdateData](raw, fallback)
	case eventWorkflowUpdate:
		return decodeInto[workflowUpdateData](raw, fallback)
	case eventSessionStart:
		return decodeInto[sessionStartData](raw, fallback)
	case eventSessionUpdate:
		return decodeInto[sessionUpdateData](raw, fallback)
	case eventModelUpdate:
		return decodeInto[modelUpdateData](raw, fallback)
	case eventAccountUpdate:
		return decodeInto[accountUpdateData](raw, fallback)
	case eventEffortUpdate:
		return decodeInto[effortUpdateData](raw, fallback)
	case eventToolsUpdate:
		return decodeInto[toolsUpdateData](raw, fallback)
	case eventPolicyViolation:
		return decodeInto[policyViolationData](raw, fallback)
	case eventAgentFallback, eventAgentUnverified:
		return decodeInto[agentFallbackData](raw, fallback)
	case eventBridgeReject:
		return decodeInto[bridgeRejectData](raw, fallback)
	case eventUINotify:
		return decodeInto[notifyData](raw, fallback)
	case eventUIStatus:
		return decodeInto[statusData](raw, fallback)
	case eventUIWidget:
		return decodeInto[widgetData](raw, fallback)
	case eventWorkerActivity:
		return decodeInto[workerActivityData](raw, fallback)
	case eventUIResolved:
		return decodeInto[uiResolvedData](raw, fallback)
	case eventUIRequest:
		return decodeInto[uiRequestData](raw, fallback)
	case eventCheckStarted:
		return decodeInto[checkStartedData](raw, fallback)
	case eventCheckFinished:
		return decodeInto[checkFinishedData](raw, fallback)
	case eventVerdict:
		return decodeInto[verdictData](raw, fallback)
	case eventOutputRejected:
		return decodeInto[outputRejectedData](raw, fallback)
	case eventOutputAccepted:
		return decodeInto[outputAcceptedData](raw, fallback)
	case eventEvidenceReport:
		return decodeInto[evidenceReportData](raw, fallback)
	case eventTransition:
		return decodeInto[transitionData](raw, fallback)
	}
	return fallback
}

func convertToolCall(src acp.ToolCallUpdate) toolCallData {
	out := toolCallData{
		ToolCallID: src.ToolCallID,
		Title:      src.Title,
		Name:       src.Name,
		Kind:       src.Kind,
		Status:     src.Status,
	}
	if len(src.Content) > 0 {
		out.Content = make([]toolview.ToolContent, len(src.Content))
		for i, item := range src.Content {
			var content *toolview.ContentBlock
			if item.Content != nil {
				content = &toolview.ContentBlock{Type: item.Content.Type, Text: item.Content.Text}
			}
			var oldText *string
			if item.OldText != nil {
				value := *item.OldText
				oldText = &value
			}
			out.Content[i] = toolview.ToolContent{
				Type:    item.Type,
				Content: content,
				Path:    item.Path,
				OldText: oldText,
				NewText: item.NewText,
			}
		}
	}
	if len(src.Locations) > 0 {
		out.Locations = make([]toolview.ToolLocation, len(src.Locations))
		for i, location := range src.Locations {
			var line *int
			if location.Line != nil {
				value := *location.Line
				line = &value
			}
			out.Locations[i] = toolview.ToolLocation{Path: location.Path, Line: line}
		}
	}
	if len(src.RawInput) > 0 {
		out.RawInput = append(json.RawMessage(nil), src.RawInput...)
	}
	if len(src.RawOutput) > 0 {
		out.RawOutput = append(json.RawMessage(nil), src.RawOutput...)
	}
	return out
}

func decodeInto[T any](raw []byte, fallback rawEventData) any {
	var out T
	if err := base.Unmarshal(raw, &out); err != nil {
		return fallback
	}
	return out
}

const (
	dialogWorkflow      = "workflow"
	workflowTitle       = "Switch to which workflow?"
	workflowMark        = "◆ "
	workflowPickedFmt   = "The next message starts in the %s workflow."
	switchWorkflowSlash = "/" + core.CmdSwitchWorkflow
	switchWorkflowDesc  = "switch between workflows, such as coding and ops"
	secretsSlash        = "/" + core.CmdSecrets
	secretsDesc         = "review what is hidden from the models and change it"
	instructionsSlash   = "/" + core.CmdInstructions
	instructionsDesc    = "edit your standing instructions, or whether this repository's own are followed"
	memorySlash         = "/" + core.CmdMemory
	memoryDesc          = "see what the models remember, and remove it"
	skillsSlash         = "/" + core.CmdSkills
	skillsDesc          = "add skills from GitHub, update or remove them"
	undoSlash           = "/" + core.CmdUndo
	undoDesc            = "undo the file changes made for your last message"
	redoSlash           = "/" + core.CmdRedo
	redoDesc            = "bring back what /undo undid"
	changesSlash        = "/" + core.CmdChanges
	changesDesc         = "show the file changes made for your last message"
	awaySlash           = "/" + core.CmdAway
	awayDesc            = "leave: the model answers for you until you run it again"
	gitInitSlash        = "/" + core.CmdGitInit
	gitInitDesc         = "make this folder a Git repository, with the history recorded so far"
	opsWorkflow         = "ops"
)

type workflowUpdateData = core.WorkflowInfo

func (a *App) applyWorkflow(info workflowUpdateData) {
	if info.Name != a.widgetsOf {
		a.statuses = map[string]string{}
		a.widgets = map[string][]string{}
	}
	a.widgetsOf = info.Name
}

func (a *App) resetWorkflow() {
	a.workflowPick = ""
}

func (a *App) workflowName() string {
	if a.run != nil {
		if name := a.activity().Workflow; name != "" {
			return name
		}
	}
	return cmp.Or(a.workflowPick, core.NormalizeType(a.settingValue("default.workflow")))
}

func (a *App) stage() string {
	if a.run == nil {
		return ""
	}
	return a.activity().Stage
}

func (a *App) pickWorkflow(name string) Cmd {
	if name == "" {
		types := core.Types()
		items := make([]overlay.DialogItem, 0, len(types))
		for _, t := range types {
			items = append(items, overlay.DialogItem{ID: t.Name, Label: core.TypeLabel(t, a.workflowName())})
		}
		sel := overlay.NewSelector(dialogWorkflow, questionTitle, items, false)
		sel.SetBody(workflowTitle)
		sel.SetNumbered(true)
		a.overlay.Push(sel)
		sel.SetCursorID(a.workflowName())
		return nil
	}
	t, err := core.LookupType(name)
	if err != nil {
		a.notice("error", err.Error())
		return nil
	}
	a.workflowPick = t.Name
	a.notice("info", fmt.Sprintf(workflowPickedFmt, t.Title))
	return nil
}

func workflowTitleOf(name string) string {
	if t, err := core.LookupType(name); err == nil {
		return t.Title
	}
	return name
}
