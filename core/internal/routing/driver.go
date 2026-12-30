// Package routing switches workflow drivers and shares tools across workflows.
package routing

import (
	"context"
	"encoding/json"
	"io/fs"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

// Driver is the workflow type a session is running. The host holds this
// one value for the whole session and calls it like any Driver, while
// switchWorkflow can replace the type underneath it between turns.
type Driver struct {
	mu     sync.RWMutex
	typ    adapter.Type
	prompt prompt.Text
	driver adapter.Driver
	// parallel are the bridge tools of the type whose calls may overlap.
	parallel []string
	readOnly []string
}

// Current is the driver of the type running now.
func (f *Driver) Current() adapter.Driver {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.driver
}

// TypeName is the name of the type running now, such as "coding".
func (f *Driver) TypeName() string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.typ.Name
}

// Stages are the stages of the type running now; nil when it has none.
func (f *Driver) Stages() *adapter.Stages {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.typ.Stages
}

// Tools are the bridge tools of the type running now.
func (f *Driver) Tools() []string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.typ.Tools
}

// Borrows says whether a tool comes from outside the current workflow, so
// that no stage of it turns the tool off.
func (f *Driver) Borrows(name string) bool {
	g, ok := f.Current().(*guestDriver)
	return ok && g.borrows(name)
}

func (f *Driver) RunsParallel(name string) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return slices.Contains(f.parallel, name)
}

func (f *Driver) ReadsOnly(name string) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return slices.Contains(f.readOnly, name)
}

// SystemPrompt is the routing prompt new agent sessions start with.
func (f *Driver) SystemPrompt() prompt.Text {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.prompt
}

// Swap makes driver the running type and returns the one it replaced.
func (f *Driver) Swap(typ adapter.Type, system prompt.Text, driver adapter.Driver, parallel, readOnly []string) adapter.Driver {
	f.mu.Lock()
	defer f.mu.Unlock()
	old := f.driver
	f.typ, f.prompt, f.driver, f.parallel, f.readOnly = typ, system, driver, parallel, readOnly
	return old
}

func (f *Driver) OnToolCall(ctx context.Context, ev adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	return f.Current().OnToolCall(ctx, ev)
}

func (f *Driver) Changed(ctx context.Context, ev adapter.ToolCallEvent, files []string) ([]string, string) {
	return f.Current().Changed(ctx, ev, files)
}

func (f *Driver) OnUsage(ctx context.Context, ev adapter.UsageEvent) {
	f.Current().OnUsage(ctx, ev)
}

func (f *Driver) OnAgentSettled(ctx context.Context, ev adapter.SettledEvent) {
	f.Current().OnAgentSettled(ctx, ev)
}

func (f *Driver) OnInput(ctx context.Context, ev adapter.InputEvent) adapter.InputResult {
	return f.Current().OnInput(ctx, ev)
}

func (f *Driver) OnResume(ctx context.Context, ev adapter.ResumeEvent) bool {
	return f.Current().OnResume(ctx, ev)
}

// stageRestarter is a driver that starts its stage again in a new session
// when a run is resumed without its agent session.
type stageRestarter interface {
	RestartsOnResume() bool
}

func (f *Driver) RestoresSession() bool {
	driver := f.Current()
	if guest, ok := driver.(*guestDriver); ok {
		driver = guest.Driver
	}
	restorer, ok := driver.(adapter.SessionRestorer)
	return ok && restorer.RestoresSession()
}

func (f *Driver) RestartsOnResume() bool {
	driver := f.Current()
	if guest, ok := driver.(*guestDriver); ok {
		driver = guest.Driver
	}
	restarter, ok := driver.(stageRestarter)
	return ok && restarter.RestartsOnResume()
}

func (f *Driver) OnSessionStart(ctx context.Context) {
	f.Current().OnSessionStart(ctx)
}

func (f *Driver) OnSessionReplaced(ctx context.Context, previous string) {
	f.Current().OnSessionReplaced(ctx, previous)
}

// Stop winds down the work of the type running now, when it knows how.
func (f *Driver) Stop(ctx context.Context) error {
	driver := f.Current()
	if guest, ok := driver.(*guestDriver); ok {
		driver = guest.Driver
	}
	if stopper, ok := driver.(adapter.Stopper); ok {
		return stopper.Stop(ctx)
	}
	return nil
}

func (f *Driver) WorkingContext(ctx context.Context, steered []working.Correction) (string, error) {
	if staged, ok := f.staged(); ok {
		return staged.WorkingContext(ctx, steered)
	}
	return "", nil
}

func (f *Driver) StageAttempt() int {
	if staged, ok := f.staged(); ok {
		return staged.StageAttempt()
	}
	return 0
}

func (f *Driver) staged() (adapter.WorkingContext, bool) {
	driver := f.Current()
	if guest, ok := driver.(*guestDriver); ok {
		driver = guest.Driver
	}
	staged, ok := driver.(adapter.WorkingContext)
	return staged, ok
}

func (f *Driver) Start(ctx context.Context, brief adapter.Brief) error {
	return f.Current().Start(ctx, brief)
}

func (f *Driver) Suspend(ctx context.Context, call adapter.Call) (string, error) {
	return f.Current().Suspend(ctx, call)
}

func (f *Driver) Resume(ctx context.Context, ret adapter.Return) error {
	return f.Current().Resume(ctx, ret)
}

func (f *Driver) ContainsVirtual(path string) bool {
	return f.Current().ContainsVirtual(path)
}

func (f *Driver) ReadVirtual(path string) ([]byte, error) {
	return f.Current().ReadVirtual(path)
}

func (f *Driver) RunFiles() (string, fs.FS) {
	return f.Current().RunFiles()
}

func (f *Driver) Describe() adapter.Description {
	return f.Current().Describe()
}

func (f *Driver) Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate adapter.Update) (adapter.ToolResult, error) {
	return f.Current().Execute(ctx, tool, callID, params, onUpdate)
}

func (f *Driver) RunCommand(ctx context.Context, name, args string) error {
	return f.Current().RunCommand(ctx, name, args)
}

func (f *Driver) Close() error {
	return f.Current().Close()
}

var _ adapter.Driver = (*Driver)(nil)
