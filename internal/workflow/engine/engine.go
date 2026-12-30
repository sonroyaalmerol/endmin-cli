// Package engine runs staged workflows. It opens a session for each stage of
// a flow.Definition, takes the stage's handoff, and moves the run on: to the
// next stage, back, into a recovery pass, to the user or to its end. What a
// workflow checks and does besides is in its Hooks.
package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/flow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

// Config is what the engine of one session works with.
type Config struct {
	// Name and Title are those of the workflow's adapter.Type.
	Name   string
	Title  string
	Flow   *flow.Definition
	Host   spec.Host
	Store  workflow.Store
	Models func() spec.ModelConfig
	// Memory is the persistent memory a stage is told of; nil for none.
	Memory *memory.Store
	// Tools are the tools a stage offers.
	Tools  func(stage int) []string
	Events func(kind string, data any)
	Finish func(adapter.Finished)
	Hooks  Hooks
}

// Hooks are what a workflow adds to the engine. Plain does nothing in each.
type Hooks interface {
	// CanStart says why a run cannot start at the stage.
	CanStart(ctx context.Context, stage int) error
	// Opening is called before the session of a stage opens.
	Opening(ctx context.Context, marker spec.Marker)
	// Advice is added to the first message of a stage.
	Advice(marker spec.Marker) []string
	// WorkingInput is what the run's working context is made with.
	WorkingInput(ctx context.Context, id string) working.Input
	// Tree identifies the state of the work; a pass that leaves it as an
	// earlier one did made no progress.
	Tree(ctx context.Context, id string) string

	// Allow says why the stage cannot end with the outcome now.
	Allow(ctx context.Context, marker spec.Marker, saved workflow.State, outcome workflow.Outcome) string
	// Check says why a handoff is refused, before its form is looked at.
	Check(ctx context.Context, h *Handoff, update adapter.Update) (refusal string, err error)
	// Gate says what is wrong with a handoff in good form.
	Gate(ctx context.Context, h *Handoff) ([]spec.Violation, error)
	// Verify has the work looked at before the handoff is saved. It may
	// change the handoff's text.
	Verify(ctx context.Context, h *Handoff, update adapter.Update) (refusal string, err error)
	// Stored is called once the handoff's file is written, and Accepted once
	// the run's state has its outcome.
	Stored(ctx context.Context, h *Handoff)
	Accepted(h *Handoff)
	// Sending is called as the session is told to move on.
	Sending(id string)

	// Escalates says whether a blocked stage goes to the user rather than
	// into a recovery pass, and EscalatedText what the user is told of an
	// escalation; empty for the engine's words.
	Escalates(stage int, saved workflow.State) bool
	EscalatedText(saved workflow.State, handoff string) string
	// Carry changes what the run carries over to the stage step opens.
	Carry(ctx context.Context, marker spec.Marker, saved workflow.State, step workflow.Transition, carry *workflow.State)
	// Leaving is called before a jump to target. It returns what the target
	// is told of the stage left.
	Leaving(ctx context.Context, marker spec.Marker, target int, brief string) string
	// RecoveryRecord is what a recovery pass is told besides the handoff that
	// blocked.
	RecoveryRecord(ctx context.Context, id string, saved workflow.State) string
	// Restore settles what an interrupted session left behind.
	Restore(ctx context.Context, id string, saved workflow.State) (workflow.State, error)

	// Returned is told the files a workflow the run called has changed.
	Returned(id string, changed []string) error

	// Finishing is called when a run ends by its last handoff, and Finished
	// completes what is reported of any run that is over.
	Finishing(ctx context.Context, marker spec.Marker, saved workflow.State, markdown string)
	Finished(done *adapter.Finished)
	// Reset drops what is only known to the session.
	Reset()
}

// Engine drives the session of a staged run.
type Engine struct {
	cfg   Config
	host  spec.Host
	store workflow.Store
	flow  *flow.Definition
	hooks Hooks

	mu           sync.Mutex
	handoffReady string
	seenCalls    map[string]struct{}
	repairFresh  bool
	baseTools    []string
	// overNote is what the next stage is told of a handoff that was too long.
	overNote        string
	remainingTokens atomic.Int64
}

// New is the engine of one session.
func New(cfg Config) *Engine {
	if cfg.Hooks == nil {
		cfg.Hooks = Plain{}
	}
	return &Engine{cfg: cfg, host: cfg.Host, store: cfg.Store, flow: cfg.Flow, hooks: cfg.Hooks}
}

// workflow is what a run saves as the name of its workflow. Coding runs save
// none: they were there before the others had stages.
func (e *Engine) workflow() string {
	if e.flow == workflow.Coding {
		return ""
	}
	return e.flow.Name
}

func (e *Engine) models() spec.ModelConfig {
	if e.cfg.Models == nil {
		return spec.ModelConfig{}
	}
	return e.cfg.Models()
}

// Emit reports an event of the run.
func (e *Engine) Emit(kind string, data any) {
	if e.cfg.Events != nil {
		e.cfg.Events(kind, data)
	}
}

// Used records how much of the model's window is left.
func (e *Engine) Used(ev adapter.UsageEvent) {
	var remaining int64
	if ev.ContextWindow > 0 {
		remaining = max(1, ev.ContextWindow-ev.PromptTokens-ev.CompletionTokens)
	}
	e.remainingTokens.Store(remaining)
}

// Execute runs one of the engine's own tools; false when the tool is not one.
func (e *Engine) Execute(ctx context.Context, tool string, params json.RawMessage, update adapter.Update) (adapter.ToolResult, bool, error) {
	switch tool {
	case ToolControl:
		result, err := e.workflowControl(ctx, params)
		return result, true, err
	case ToolHandoff:
		result, err := e.workflowHandoff(ctx, params, update)
		return result, true, err
	}
	return adapter.ToolResult{}, false, nil
}

// RunCommand runs one of the engine's own commands; false when the command is
// not one.
func (e *Engine) RunCommand(ctx context.Context, name, args string) (bool, error) {
	switch name {
	case CmdStart:
		return true, e.cmdWorkflow(ctx, args)
	case CmdBegin:
		return true, e.cmdWorkflowBegin(ctx, args)
	case CmdNext:
		return true, e.cmdWorkflowNext(ctx, args)
	}
	return false, nil
}

func (e *Engine) cmdWorkflow(ctx context.Context, args string) error {
	task := strings.TrimSpace(args)
	if task == "" {
		e.host.Notify(spec.LevelWarning, workflow.NotifyUsageWorkflow)
		return nil
	}
	if _, live := e.LiveMarker(); live {
		e.host.Notify(spec.LevelWarning, workflow.NotifyStageStillRunning)
		return nil
	}
	return e.openRun(ctx, task, 0, task, "")
}

// Tools are the engine's tools, for a session of the stage; -1 for none yet.
func Tools(def *flow.Definition, stage int) []adapter.ToolSpec {
	inactive := false
	return []adapter.ToolSpec{
		{
			Name:          ToolControl,
			Label:         workflow.ToolWorkflowControlLabel,
			Description:   workflow.ToolWorkflowControlDesc.Text(),
			DefaultActive: &inactive,
			Parameters:    json.RawMessage(fmt.Sprintf(controlSchema, quoted(def.Names()), quoted(controlStageDesc), quoted(controlBriefDesc))),
		},
		{
			Name:          ToolHandoff,
			Label:         workflow.ToolWorkflowHandoffLabel,
			Description:   handoffDescription(def),
			DefaultActive: &inactive,
			Parameters:    HandoffSchema(def, stage),
		},
	}
}

func handoffDescription(def *flow.Definition) prompt.Text {
	if def == workflow.Coding {
		return workflow.ToolWorkflowHandoffDesc.Text()
	}
	return handoffDesc.Text()
}

// Commands are the engine's commands.
func Commands() []adapter.CommandSpec {
	return []adapter.CommandSpec{
		{Name: CmdStart, Description: workflow.CmdWorkflowDesc},
		{Name: CmdBegin, Description: workflow.CmdWorkflowBeginDesc},
		{Name: CmdNext, Description: workflow.CmdWorkflowNextDesc},
	}
}

// HandoffSchema is the parameters of the handoff tool in a stage; -1 for any.
func HandoffSchema(def *flow.Definition, stage int) json.RawMessage {
	outcomes := flow.Outcomes
	if def.Valid(stage) {
		outcomes = def.Stages[stage].Schema.Outcomes
	}
	phrases := make([]string, len(outcomes))
	for i, outcome := range outcomes {
		phrases[i] = string(outcome) + ": " + cmp.Or(def.Outcomes[outcome], outcomeMeaning[outcome]) + "."
	}
	return json.RawMessage(fmt.Sprintf(handoffToolSchema, quoted(outcomes), quoted(strings.Join(phrases, " "))))
}

func quoted(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err) // strings always encode
	}
	return string(raw)
}
