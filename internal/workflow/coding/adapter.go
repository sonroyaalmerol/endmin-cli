package coding

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/execrun"
)

// The coding engine speaks the adapter contract. These names keep the engine
// code short; they are the same types, not copies.
type (
	InputAction   = adapter.InputAction
	InputEvent    = adapter.InputEvent
	InputResult   = adapter.InputResult
	ToolCallEvent = adapter.ToolCallEvent
	UsageEvent    = adapter.UsageEvent
	SettledEvent  = adapter.SettledEvent
	ToolResult    = adapter.ToolResult
	ResumeEvent   = adapter.ResumeEvent
	Description   = adapter.Description
	ToolSpec      = adapter.ToolSpec
	CommandSpec   = adapter.CommandSpec
	RunOpts       = adapter.RunOpts
	Result        = adapter.Result
	Runner        = adapter.Runner
	SkillSource   = adapter.SkillSource
	Update        = adapter.Update
)

const (
	InputContinue  = adapter.InputContinue
	InputHandled   = adapter.InputHandled
	InputTransform = adapter.InputTransform
)

var _ adapter.Driver = (*Engine)(nil)

// ExecRunner runs commands as local processes.
type ExecRunner = execrun.Runner
