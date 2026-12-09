package workflow

import "github.com/sonroyaalmerol/snry-agy/agent"

type EventType = agent.EventType

const (
	EventError           EventType = "error"
	EventStageUpdate     EventType = "stage_update"
	EventSessionStart    EventType = "session_start"
	EventModelUpdate     EventType = "model_update"
	EventEffortUpdate    EventType = "effort_update"
	EventToolsUpdate     EventType = "tools_update"
	EventPolicyViolation EventType = "policy_violation"
	EventBridgeReject    EventType = "bridge_reject"
	EventUINotify        EventType = "ui_notify"
	EventUIStatus        EventType = "ui_status"
	EventUIWidget        EventType = "ui_widget"
	EventUIRequest       EventType = "ui_request"
)
