package core

import (
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

type Subscription = base.Subscription[Event]

type Event struct {
	RunID     string    `json:"runId"`
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      any       `json:"data,omitempty"`
}
