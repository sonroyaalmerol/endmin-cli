package workflow

import (
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

type EventType = agent.EventType

type ErrorData struct {
	Message string `json:"message"`
}

type UserMessageData struct {
	Text string `json:"text"`
	Kind string `json:"kind"`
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
	EventQueueUpdate     EventType = "queue_update"
	EventQueueRestored   EventType = "queue_restored"
	EventUserMessage     EventType = "user_message"
	EventOutputRejected  EventType = endmin.EventOutputRejected
	EventOutputAccepted  EventType = endmin.EventOutputAccepted
	EventVerdict         EventType = endmin.EventVerdict
	EventTransition      EventType = endmin.EventTransition

	EventKnowledgeIndexed EventType = endmin.EventKnowledgeIndexed
	EventKnowledgeFailed  EventType = endmin.EventKnowledgeFailed
	EventCheckStarted     EventType = endmin.EventCheckStarted
	EventCheckFinished    EventType = endmin.EventCheckFinished
	EventEvidenceReport   EventType = endmin.EventEvidenceReport
)

type (
	OutputRejectedData = endmin.OutputRejectedData
	OutputAcceptedData = endmin.OutputAcceptedData
	VerdictData        = endmin.VerdictData
	TransitionData     = endmin.TransitionData

	KnowledgeIndexedData = endmin.KnowledgeIndexedData
	KnowledgeFailedData  = endmin.KnowledgeFailedData
	CheckStartedData     = endmin.CheckStartedData
	CheckFinishedData    = endmin.CheckFinishedData
	EvidenceReportData   = endmin.EvidenceReportData
)
