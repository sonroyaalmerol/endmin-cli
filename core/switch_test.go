package core

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/coding"
)

const opsPrompt = "You run the ops workflow."

// opsDriver is a second workflow type for the switching tests. It records
// the prompts it is given and handles them itself, so no agent turn runs.
type opsDriver struct {
	mu      sync.Mutex
	inputs  []string
	started int
}

func (d *opsDriver) OnToolCall(context.Context, adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	return nil, nil
}
func (d *opsDriver) OnUsage(context.Context, adapter.UsageEvent)          {}
func (d *opsDriver) OnAgentSettled(context.Context, adapter.SettledEvent) {}
func (d *opsDriver) OnInput(_ context.Context, ev adapter.InputEvent) adapter.InputResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inputs = append(d.inputs, ev.Text)
	return adapter.InputResult{Action: adapter.InputHandled}
}
func (d *opsDriver) OnResume(context.Context, adapter.ResumeEvent) bool { return false }
func (d *opsDriver) OnSessionStart(context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.started++
}
func (d *opsDriver) OnSessionReplaced(context.Context, string) {}
func (d *opsDriver) ContainsVirtual(string) bool               { return false }
func (d *opsDriver) ReadVirtual(string) ([]byte, error)        { return nil, nil }
func (d *opsDriver) Describe() adapter.Description             { return adapter.Description{} }
func (d *opsDriver) Execute(context.Context, string, string, json.RawMessage, adapter.Update) (adapter.ToolResult, error) {
	return adapter.ToolResult{}, nil
}
func (d *opsDriver) RunCommand(context.Context, string, string) error { return nil }
func (d *opsDriver) Close() error                                     { return nil }

func (d *opsDriver) snapshot() ([]string, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.inputs...), d.started
}

// withOpsType replaces the ops workflow type with a fake for one test and
// returns the driver the host builds for it.
func withOpsType(t *testing.T) *opsDriver {
	t.Helper()
	driver := &opsDriver{}
	saved := builtinTypes
	builtinTypes = []Type{coding.Type(), {
		Name:        "ops",
		Title:       "Ops",
		Description: "Operating servers and services.",
		Prompt:      opsPrompt,
		Describe:    func(spec.ModelConfig) adapter.Description { return adapter.Description{} },
		New:         func(adapter.Deps) (adapter.Driver, error) { return driver, nil },
	}}
	t.Cleanup(func() { builtinTypes = saved })
	return driver
}

// fakeRouter answers every routing question with pick.
type fakeRouter struct {
	mu    sync.Mutex
	pick  string
	calls int
}

func (r *fakeRouter) Route(_ context.Context, _, _ string, _ []llm.RouteChoice) (string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return r.pick, "it restarts services on a server", nil
}

func (r *fakeRouter) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// selectAnswerer answers every select request with the option that starts
// with prefix, and records the titles it was shown.
type selectAnswerer struct {
	mu     sync.Mutex
	host   *Host
	prefix string
	titles []string
}

func (a *selectAnswerer) sink(event HostEvent) {
	request, ok := event.Data.(uiRequest)
	if event.Type != EventUIRequest || !ok || request.Kind != "select" {
		return
	}
	a.mu.Lock()
	a.titles = append(a.titles, request.Title)
	host, prefix := a.host, a.prefix
	a.mu.Unlock()
	for _, option := range request.Options {
		if strings.HasPrefix(option, prefix) {
			if err := host.RespondUI(request.RequestID, option, true); err != nil {
				panic(err)
			}
			return
		}
	}
}

func (a *selectAnswerer) shown() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.titles...)
}

func TestSwitchWorkflowCommandStartsASessionOfTheNamedType(t *testing.T) {
	ops := withOpsType(t)
	f := newFixture(t, nil)
	before := len(f.fake.NewSessions())

	if err := f.host.Input(t.Context(), "/switch-workflow ops", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		_, started := ops.snapshot()
		return started == 1
	}, "the ops driver to start its session")

	if got := f.host.WorkflowType(); got != "ops" {
		t.Fatalf("WorkflowType = %q, want ops", got)
	}
	sessions := f.fake.NewSessions()
	if len(sessions) <= before {
		t.Fatal("switching did not start a new agent session")
	}
	meta := sessions[len(sessions)-1].Meta
	if meta == nil || meta.Antigravity == nil || meta.Antigravity.SystemPrompt == nil ||
		!strings.HasPrefix(meta.Antigravity.SystemPrompt.Append, opsPrompt) {
		t.Fatalf("the new session does not start with the ops prompt: %+v", meta)
	}
}

func TestRoutingSwitchesWhenTheUserAcceptsTheSuggestion(t *testing.T) {
	ops := withOpsType(t)
	answers := &selectAnswerer{prefix: "Switch to"}
	f := newFixture(t, func(opts *Options) { opts.HasUI = true; opts.Events = answers.sink })
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	f.host.router = &fakeRouter{pick: "ops"}

	prompt := "restart the nginx service on the staging box"
	if err := f.host.Input(t.Context(), prompt, DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		inputs, _ := ops.snapshot()
		return len(inputs) == 1
	}, "the prompt to reach the ops workflow")

	if got := f.host.WorkflowType(); got != "ops" {
		t.Fatalf("WorkflowType = %q, want ops", got)
	}
	if inputs, _ := ops.snapshot(); inputs[0] != prompt {
		t.Fatalf("ops received %q, want the typed prompt", inputs[0])
	}
	shown := answers.shown()
	if len(shown) != 1 || !strings.Contains(shown[0], "fits the Ops workflow better") || !strings.Contains(shown[0], "Switch from the Coding workflow?") {
		t.Fatalf("suggestion titles = %q", shown)
	}
}

func TestRoutingStaysAndDoesNotAskAgainWhenTheUserDeclines(t *testing.T) {
	withOpsType(t)
	answers := &selectAnswerer{prefix: "Stay in"}
	var log eventLog
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.Events = func(event HostEvent) { answers.sink(event); log.sink(event) }
	})
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	router := &fakeRouter{pick: "ops"}
	f.host.router = router

	for _, prompt := range []string{"restart the nginx service on staging", "and rotate its certificates too please"} {
		if err := f.host.Input(t.Context(), prompt, DeliverAsFollowUp); err != nil {
			t.Fatal(err)
		}
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return router.count() == 2 }, "both prompts to be routed")
	testkit.WaitFor(t, 5*time.Second, func() bool { return log.count(EventUserMessage) == 2 }, "both prompts to be delivered")

	if got := f.host.WorkflowType(); got != TypeCoding {
		t.Fatalf("WorkflowType = %q, want %q", got, TypeCoding)
	}
	if shown := answers.shown(); len(shown) != 1 {
		t.Fatalf("the declined suggestion was shown %d times, want 1", len(shown))
	}
}

func TestRoutingNeedsAnotherWorkflowType(t *testing.T) {
	saved := builtinTypes
	builtinTypes = []Type{coding.Type()}
	t.Cleanup(func() { builtinTypes = saved })
	f := newFixture(t, func(opts *Options) { opts.HasUI = true })
	router := &fakeRouter{pick: "ops"}
	f.host.router = router
	if f.host.shouldRoute("restart the nginx service on the staging box") {
		t.Fatal("a session with one workflow type must not ask the classifier")
	}
}
