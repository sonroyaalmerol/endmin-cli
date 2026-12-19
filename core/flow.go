package core

import (
	"context"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// flowDriver is the workflow type a session is running. The host holds this
// one value for the whole session and calls it like any Driver, while
// switchWorkflow can replace the type underneath it between turns.
type flowDriver struct {
	mu     sync.RWMutex
	typ    adapter.Type
	prompt prompt.Text
	driver adapter.Driver
	// parallel are the bridge tools of the type whose calls may overlap.
	parallel []string
}

// current is the driver of the type running now.
func (f *flowDriver) current() adapter.Driver {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.driver
}

// typeName is the name of the type running now, such as "coding".
func (f *flowDriver) typeName() string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.typ.Name
}

// tools are the bridge tools of the type running now.
func (f *flowDriver) tools() []string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.typ.Tools
}

// borrows says whether a tool comes from outside the current workflow, so
// that no stage of it turns the tool off.
func (f *flowDriver) borrows(name string) bool {
	g, ok := f.current().(*guestDriver)
	return ok && g.borrows(name)
}

func (f *flowDriver) runsParallel(name string) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return slices.Contains(f.parallel, name)
}

// systemPrompt is the routing prompt new agent sessions start with.
func (f *flowDriver) systemPrompt() prompt.Text {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.prompt
}

// swap makes driver the running type and returns the one it replaced.
func (f *flowDriver) swap(typ adapter.Type, system prompt.Text, driver adapter.Driver, parallel []string) adapter.Driver {
	f.mu.Lock()
	defer f.mu.Unlock()
	old := f.driver
	f.typ, f.prompt, f.driver, f.parallel = typ, system, driver, parallel
	return old
}

func (f *flowDriver) OnToolCall(ctx context.Context, ev adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	return f.current().OnToolCall(ctx, ev)
}

func (f *flowDriver) Changed(ctx context.Context, ev adapter.ToolCallEvent, files []string) ([]string, string) {
	return f.current().Changed(ctx, ev, files)
}

func (f *flowDriver) OnUsage(ctx context.Context, ev adapter.UsageEvent) {
	f.current().OnUsage(ctx, ev)
}

func (f *flowDriver) OnAgentSettled(ctx context.Context, ev adapter.SettledEvent) {
	f.current().OnAgentSettled(ctx, ev)
}

func (f *flowDriver) OnInput(ctx context.Context, ev adapter.InputEvent) adapter.InputResult {
	return f.current().OnInput(ctx, ev)
}

func (f *flowDriver) OnResume(ctx context.Context, ev adapter.ResumeEvent) bool {
	return f.current().OnResume(ctx, ev)
}

// stageRestarter is a driver that starts its stage again in a new session
// when a run is resumed without its agent session.
type stageRestarter interface {
	RestartsOnResume() bool
}

func (f *flowDriver) restartsOnResume() bool {
	driver := f.current()
	if guest, ok := driver.(*guestDriver); ok {
		driver = guest.Driver
	}
	restarter, ok := driver.(stageRestarter)
	return ok && restarter.RestartsOnResume()
}

func (f *flowDriver) OnSessionStart(ctx context.Context) {
	f.current().OnSessionStart(ctx)
}

func (f *flowDriver) OnSessionReplaced(ctx context.Context, previous string) {
	f.current().OnSessionReplaced(ctx, previous)
}

func (f *flowDriver) ContainsVirtual(path string) bool {
	return f.current().ContainsVirtual(path)
}

func (f *flowDriver) ReadVirtual(path string) ([]byte, error) {
	return f.current().ReadVirtual(path)
}

func (f *flowDriver) Describe() adapter.Description {
	return f.current().Describe()
}

func (f *flowDriver) Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate adapter.Update) (adapter.ToolResult, error) {
	return f.current().Execute(ctx, tool, callID, params, onUpdate)
}

func (f *flowDriver) RunCommand(ctx context.Context, name, args string) error {
	return f.current().RunCommand(ctx, name, args)
}

func (f *flowDriver) Close() error {
	return f.current().Close()
}

var _ adapter.Driver = (*flowDriver)(nil)

// newDriver builds a session driver of type wt over this host.
func (h *Host) newDriver(wt adapter.Type) (adapter.Driver, error) {
	return wt.New(adapter.Deps{
		Host:      h,
		Runner:    h.opts.Runner,
		Doer:      h.opts.Doer,
		AgentDir:  h.opts.AgentDir,
		Models:    h.models,
		Secrets:   h.opts.Secrets,
		Guide:     h.guide,
		Setting:   h.opts.Setting,
		Env:       h.opts.Env,
		Registry:  h.opts.Registry,
		Memory:    h.memoryStore(),
		Vault:     h.vault,
		ToModel:   h.toModel,
		AgentLoop: h.runAgentLoop,
		Metrics:   h.metrics,
		Watch:     h.watchChanges,
		Previews:  h.opts.Previews,
		GitHub:    h.opts.GitHub,
		Events: func(kind string, data any) {
			h.recordWorkflowEvent(data)
			h.emit(agent.EventType(kind), h.SessionID(), data)
		},
		OnAccount: func(provider, from, to, reason string) {
			h.emit(EventAccountUpdate, h.SessionID(), AccountUpdate{Provider: provider, Account: to, From: from, Reason: reason})
		},
	})
}

// useType makes driver, of type wt, the one the session runs: its routing
// prompt starts new agent sessions and its tools are the ones offered. It
// returns the driver it replaced, nil the first time.
func (h *Host) useType(wt adapter.Type, driver adapter.Driver) adapter.Driver {
	system := wt.Prompt
	if h.opts.SystemPrompt != "" {
		// The operator's own system prompt replaces the type's.
		system = prompt.Content(h.opts.SystemPrompt)
	}
	sets := wt.ToolSets
	if sets == nil {
		sets = adapter.DescribedToolSets
	}
	description := wt.Describe(h.models())
	known, active := sets(description)
	h.tools.setSets(known, active)
	var parallel []string
	for _, tool := range description.Tools {
		if tool.ExecutionMode == adapter.ExecutionParallel {
			parallel = append(parallel, tool.Name)
		}
	}
	return h.driver.swap(wt, system, driver, parallel)
}
