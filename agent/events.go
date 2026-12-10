package agent

import (
	"encoding/json"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/pubsub"
)

type Subscription = pubsub.Subscription[Event]

type EventType string

const (
	EventTurnStart          EventType = "turn_start"
	EventTurnEnd            EventType = "turn_end"
	EventMessageChunk       EventType = "message_chunk"
	EventThoughtChunk       EventType = "thought_chunk"
	EventToolCall           EventType = "tool_call"
	EventToolCallUpdate     EventType = "tool_call_update"
	EventPlan               EventType = "plan"
	EventModeUpdate         EventType = "mode_update"
	EventUsage              EventType = "usage"
	EventPermissionRequest  EventType = "permission_request"
	EventPermissionResolved EventType = "permission_resolved"
	EventError              EventType = "error"
	EventSessionUpdate      EventType = "session_update"
)

type Event struct {
	Type      EventType `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      any       `json:"data,omitempty"`
}

type TurnStart struct {
	Cwd   string `json:"cwd,omitempty"`
	Mode  string `json:"mode,omitempty"`
	Model string `json:"model,omitempty"`
}

type TurnEnd struct {
	StopReason   acp.StopReason `json:"stopReason"`
	ErrorMessage string         `json:"errorMessage,omitempty"`
}

type TextChunk struct {
	Content acp.ContentBlock `json:"content"`
}

type ModeUpdate struct {
	ModeID string `json:"modeId"`
}

type ErrorData struct {
	Message string `json:"message"`
}

type SessionUpdateData struct {
	Kind   string          `json:"kind"`
	Update json.RawMessage `json:"update"`
}

type PermissionPrompt struct {
	RequestID string                 `json:"requestId"`
	SessionID string                 `json:"sessionId"`
	ToolCall  acp.ToolCallUpdate     `json:"toolCall"`
	Options   []acp.PermissionOption `json:"options"`
}

type PermissionResolved struct {
	RequestID string `json:"requestId"`
	SessionID string `json:"sessionId"`
	OptionID  string `json:"optionId,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Cancelled bool   `json:"cancelled"`
}
