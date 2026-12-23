// Package driver runs a validated declarative workflow manifest behind adapter.Driver.
package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
)

type Checkpoint struct {
	StepIndex int                       `json:"stepIndex"`
	StepName  string                    `json:"stepName,omitempty"`
	StepsRun  int                       `json:"stepsRun,omitempty"`
	Attempts  map[string]int            `json:"attempts,omitempty"`
	Vars      map[string]string         `json:"vars,omitempty"`
	Artifacts map[string]string         `json:"artifacts,omitempty"`
	Outcome   string                    `json:"outcome,omitempty"`
	Report    string                    `json:"report,omitempty"`
	Trail     progress.Trail            `json:"trail,omitempty"`
	Errors    map[string]progress.Trail `json:"errors,omitempty"`
}

func MarshalCheckpoint(c Checkpoint) (string, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("declarative: checkpoint: %w", err)
	}
	return string(data), nil
}

func UnmarshalCheckpoint(data string) (Checkpoint, error) {
	if strings.TrimSpace(data) == "" {
		return Checkpoint{}, errors.New("declarative: checkpoint is empty")
	}
	var c Checkpoint
	if err := json.Unmarshal([]byte(data), &c); err != nil {
		return Checkpoint{}, fmt.Errorf("declarative: checkpoint: %w", err)
	}
	if c.StepIndex < 0 {
		return Checkpoint{}, errors.New("declarative: checkpoint step index must not be negative")
	}
	if c.Attempts == nil {
		c.Attempts = map[string]int{}
	}
	if c.Vars == nil {
		c.Vars = map[string]string{}
	}
	if c.Artifacts == nil {
		c.Artifacts = map[string]string{}
	}
	if c.Errors == nil {
		c.Errors = map[string]progress.Trail{}
	}
	return c, nil
}
