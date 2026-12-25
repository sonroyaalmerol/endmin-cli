package adapter

import (
	"encoding/json"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// The events the host sends a Driver, and what the Driver answers.

// InputAction says what the host does with a prompt the user typed.
type InputAction string

const (
	InputContinue  InputAction = "continue"
	InputHandled   InputAction = "handled"
	InputTransform InputAction = "transform"
)

// InputEvent is a prompt the user typed, before the model sees it.
type InputEvent struct {
	Text      string
	Source    string
	HasImages bool
}

// InputResult is the Driver's answer to an InputEvent.
type InputResult struct {
	Action    InputAction    `json:"action,omitempty"`
	Text      string         `json:"text,omitempty"`
	SendAfter *spec.SendSpec `json:"sendAfter,omitempty"`
}

// ToolCallEvent is a tool call the model made, before it runs.
type ToolCallEvent struct {
	ID       string
	ToolName string
	Input    map[string]any
}

// UsageEvent reports the token use of the last model turn.
type UsageEvent struct {
	PromptTokens     int64
	CompletionTokens int64
	ContextWindow    int64
}

// SettledEvent says the model finished its turn.
type SettledEvent struct {
	Aborted bool
}

// ToolResult is what a workflow tool returns to the model.
type ToolResult struct {
	Text      string         `json:"text"`
	Details   map[string]any `json:"details,omitempty"`
	IsError   bool           `json:"isError,omitempty"`
	Terminate bool           `json:"terminate,omitempty"`
	// Images go with Text to a model that can see them.
	Images []llm.Image `json:"-"`
}

// ResumeEvent says a saved session was opened again.
type ResumeEvent struct {
	Reattached  bool
	Interrupted bool
}

// Description lists the tools and commands a workflow type offers.
type Description struct {
	Tools    []ToolSpec    `json:"tools"`
	Commands []CommandSpec `json:"commands"`
}

// How calls to a tool run: one that only reads may overlap with others like it.
const (
	ExecutionParallel   = "parallel"
	ExecutionSequential = "sequential"
)

type ToolSpec struct {
	Name          string          `json:"name"`
	Label         string          `json:"label"`
	Description   prompt.Text     `json:"description"`
	Parameters    json.RawMessage `json:"parameters"`
	ExecutionMode string          `json:"executionMode,omitempty"`
	ReadOnly      *bool           `json:"readOnly,omitempty"`
	DefaultActive *bool           `json:"defaultActive,omitempty"`
	Prompt        prompt.Text     `json:"-"`
	Deferred      bool            `json:"deferred,omitempty"`
}

func (t ToolSpec) OnlyReads() bool {
	if t.ReadOnly != nil {
		return *t.ReadOnly
	}
	return t.ExecutionMode == ExecutionParallel
}

type CommandSpec struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// The types a Runner works with, so that a workflow type needs only this
// package.
type (
	Runner  = command.Runner
	RunOpts = command.RunOpts
	Result  = command.Result
)
