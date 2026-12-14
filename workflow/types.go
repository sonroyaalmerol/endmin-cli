package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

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

type Type struct {
	Name         string
	Title        string
	SystemPrompt func() (string, error)
	Describe     func(endmin.ModelConfig) endmin.Description
	New          func(*Host, Options) (Driver, error)
}

const (
	TypeCoding  = "coding"
	DefaultType = TypeCoding
)

var ErrUnknownType = errors.New("workflow: unknown workflow type")

var builtinTypes = []Type{codingType()}

func NormalizeType(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return DefaultType
	}
	return name
}

func LookupType(name string) (Type, error) {
	normalized := NormalizeType(name)
	for _, t := range builtinTypes {
		if t.Name == normalized {
			return t, nil
		}
	}
	return Type{}, fmt.Errorf("%w: %q", ErrUnknownType, name)
}

func Types() []Type {
	return slices.Clone(builtinTypes)
}

var _ Driver = (*endmin.Engine)(nil)
