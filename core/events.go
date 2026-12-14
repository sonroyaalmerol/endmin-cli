package core

import (
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

const (
	EventQueueUpdate   = string(workflow.EventQueueUpdate)
	EventQueueRestored = string(workflow.EventQueueRestored)
	EventUserMessage   = string(workflow.EventUserMessage)
)

type Queue = workflow.Queue

type UserMessageData = workflow.UserMessageData

type Subscription = pubsub.Subscription[Event]

type Event struct {
	RunID     string    `json:"runId"`
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      any       `json:"data,omitempty"`
}
