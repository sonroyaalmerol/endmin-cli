package workflow

import (
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp"
)

type EventType = agent.EventType

type ErrorData struct {
	Message string `json:"message"`
}

type AgentFallback struct {
	Agent   string `json:"agent,omitempty"`
	LogFile string `json:"logFile,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

const (
	EventError           EventType = "error"
	EventStageUpdate     EventType = "stage_update"
	EventSessionStart    EventType = "session_start"
	EventModelUpdate     EventType = "model_update"
	EventEffortUpdate    EventType = "effort_update"
	EventToolsUpdate     EventType = "tools_update"
	EventPolicyViolation EventType = "policy_violation"
	EventAgentFallback   EventType = "agent_fallback"
	EventAgentUnverified EventType = "agent_unverified"
	EventBridgeReject    EventType = "bridge_reject"
	EventUINotify        EventType = "ui_notify"
	EventUIStatus        EventType = "ui_status"
	EventUIWidget        EventType = "ui_widget"
	EventUIRequest       EventType = "ui_request"
	EventOutputRejected  EventType = mwp.EventOutputRejected
	EventOutputAccepted  EventType = mwp.EventOutputAccepted
	EventVerdict         EventType = mwp.EventVerdict

	EventKnowledgeIndexed EventType = mwp.EventKnowledgeIndexed
	EventKnowledgeFailed  EventType = mwp.EventKnowledgeFailed
)

type (
	OutputRejectedData = mwp.OutputRejectedData
	OutputAcceptedData = mwp.OutputAcceptedData
	VerdictData        = mwp.VerdictData

	KnowledgeIndexedData = mwp.KnowledgeIndexedData
	KnowledgeFailedData  = mwp.KnowledgeFailedData
)
