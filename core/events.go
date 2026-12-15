package core

import (
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

type Queue = workflow.Queue

type Subscription = pubsub.Subscription[Event]

type Event struct {
	RunID     string    `json:"runId"`
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      any       `json:"data,omitempty"`
}
