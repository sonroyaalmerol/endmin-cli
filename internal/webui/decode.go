package webui

import (
	"encoding/json"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

const (
	eventTurnStart          = "turn_start"
	eventTurnEnd            = "turn_end"
	eventQueueUpdate        = "queue_update"
	eventQueueRestored      = "queue_restored"
	eventUserMessage        = "user_message"
	eventMessageChunk       = "message_chunk"
	eventThoughtChunk       = "thought_chunk"
	eventToolCall           = "tool_call"
	eventToolCallUpdate     = "tool_call_update"
	eventPlan               = "plan"
	eventModeUpdate         = "mode_update"
	eventUsage              = "usage"
	eventPermissionRequest  = "permission_request"
	eventPermissionResolved = "permission_resolved"
	eventError              = "error"
	eventStageUpdate        = "stage_update"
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
	eventCheckStarted       = "check_started"
	eventCheckFinished      = "check_finished"
	eventVerdict            = "verdict"
	eventOutputRejected     = "output_rejected"
	eventOutputAccepted     = "output_accepted"
	eventEvidenceReport     = "evidence_report"
	eventKnowledgeIndexed   = "knowledge_indexed"
	eventKnowledgeFailed    = "knowledge_failed"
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

type contentBlockData struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type textChunkData struct {
	Content contentBlockData `json:"content"`
}

type toolContentData struct {
	Type    string            `json:"type"`
	Content *contentBlockData `json:"content"`
	Path    string            `json:"path"`
	OldText *string           `json:"oldText"`
	NewText string            `json:"newText"`
}

type toolLocationData struct {
	Path string `json:"path"`
	Line *int   `json:"line"`
}

type toolCallData struct {
	ToolCallID string            `json:"toolCallId"`
	Title      string            `json:"title"`
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	Status     string            `json:"status"`
	Content    []toolContentData `json:"content"`
	Locations  []toolLocationData
	RawInput   json.RawMessage `json:"rawInput"`
	RawOutput  json.RawMessage `json:"rawOutput"`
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

type usageMetaData struct {
	PromptTokens     int64 `json:"promptTokens"`
	CompletionTokens int64 `json:"completionTokens"`
}

type usageData struct {
	Used int64          `json:"used"`
	Size int64          `json:"size"`
	Meta *usageMetaData `json:"_meta"`
}

type planEntryData struct {
	Content  string `json:"content"`
	Priority string `json:"priority"`
	Status   string `json:"status"`
}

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

type configOptionData struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	CurrentValue string `json:"currentValue"`
}

type sessionConfigUpdateData struct {
	ConfigOptions []configOptionData `json:"configOptions"`
}

type sessionInfoData struct {
	Title string `json:"title"`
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

type widgetData struct {
	Key   string   `json:"key"`
	Lines []string `json:"lines"`
}

type uiRequestData struct {
	RequestID string   `json:"requestId"`
	Kind      string   `json:"kind"`
	Title     string   `json:"title"`
	Options   []string `json:"options"`
	Content   string   `json:"content"`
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
	Stage   string `json:"stage"`
	Path    string `json:"path"`
	Outcome string `json:"outcome"`
}

type evidenceReportData struct {
	Stage      string   `json:"stage"`
	Unverified []string `json:"unverified"`
	Reasons    []string `json:"reasons"`
}

type knowledgeIndexedData struct {
	Run      string `json:"run"`
	Chunks   int    `json:"chunks"`
	Entities int    `json:"entities"`
}

type knowledgeFailedData struct {
	Run   string `json:"run"`
	Error string `json:"error"`
}

type rawEventData struct {
	Type string
	Raw  string
}

func decodeEvent(ev core.Event) any {
	if ev.Data == nil {
		return nil
	}
	raw, err := json.Marshal(ev.Data)
	if err != nil {
		return rawEventData{Type: ev.Type, Raw: err.Error()}
	}
	fallback := rawEventData{Type: ev.Type, Raw: string(raw)}
	switch ev.Type {
	case eventTurnStart:
		return decodeInto[turnStartData](raw, fallback)
	case eventTurnEnd:
		return decodeInto[turnEndData](raw, fallback)
	case eventQueueUpdate, eventQueueRestored:
		return decodeInto[queueData](raw, fallback)
	case eventUserMessage:
		return decodeInto[userMessageData](raw, fallback)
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
	case eventUsage:
		return decodeInto[usageData](raw, fallback)
	case eventPlan:
		return decodeInto[planData](raw, fallback)
	case eventModeUpdate:
		return decodeInto[modeUpdateData](raw, fallback)
	case eventStageUpdate:
		return decodeInto[stageUpdateData](raw, fallback)
	case eventSessionStart:
		return decodeInto[sessionStartData](raw, fallback)
	case eventSessionUpdate:
		return decodeInto[sessionUpdateData](raw, fallback)
	case eventModelUpdate:
		return decodeInto[modelUpdateData](raw, fallback)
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
	case eventKnowledgeIndexed:
		return decodeInto[knowledgeIndexedData](raw, fallback)
	case eventKnowledgeFailed:
		return decodeInto[knowledgeFailedData](raw, fallback)
	default:
		return fallback
	}
}

func decodeInto[T any](raw []byte, fallback rawEventData) any {
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		return fallback
	}
	return value
}
