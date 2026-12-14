package workflow

import (
	"context"
	"encoding/json"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

type Driver interface {
	OnToolCall(ctx context.Context, ev endmin.ToolCallEvent) (*endmin.Block, map[string]any)
	OnUsage(ctx context.Context, ev endmin.UsageEvent)
	OnAgentSettled(ctx context.Context, ev endmin.SettledEvent)
	OnInput(ctx context.Context, ev endmin.InputEvent) endmin.InputResult
	OnResume(ctx context.Context, ev endmin.ResumeEvent) bool
	OnSessionStart(ctx context.Context)
	OnSessionReplaced(ctx context.Context, previous string)
	HasKnowledgeMap(id string) bool
	ContainsVirtual(path string) bool
	ReadVirtual(path string) ([]byte, error)
	Describe() endmin.Description
	Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate endmin.Update) (endmin.ToolResult, error)
	RunCommand(ctx context.Context, name, args string) error
	Close() error
}

var _ Driver = (*endmin.Engine)(nil)
