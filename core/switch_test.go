package core

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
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
func (d *opsDriver) Changed(context.Context, adapter.ToolCallEvent, []string) ([]string, string) {
	return nil, ""
}
func (d *opsDriver) ContainsVirtual(string) bool        { return false }
func (d *opsDriver) ReadVirtual(string) ([]byte, error) { return nil, nil }
func (d *opsDriver) Describe() adapter.Description      { return adapter.Description{} }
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
	builtinTypes = []adapter.Type{coding.Type(), {
		Name:        "ops",
		Title:       "Ops",
		Description: "Operating servers and services.",
		Prompt:      prompt.New("test/ops", opsPrompt).Text(),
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

func (r *fakeRouter) Route(_ context.Context, _, _ string, _ []classifier.RouteChoice) (string, string, error) {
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

	// What was said in the coding workflow goes along.
	f.host.said.asked("check my k8s cluster for issues")
	f.host.said.said("comet is crash-looping because of a stale ip rule")
	f.host.said.answered()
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
	prompt := meta.Antigravity.SystemPrompt.Append
	for _, want := range []string{"in the Coding workflow", "User: check my k8s cluster for issues", "Assistant: comet is crash-looping because of a stale ip rule"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("the new session was not told what was said, missing %q:\n%s", want, prompt)
		}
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
	builtinTypes = []adapter.Type{coding.Type()}
	t.Cleanup(func() { builtinTypes = saved })
	f := newFixture(t, func(opts *Options) { opts.HasUI = true })
	router := &fakeRouter{pick: "ops"}
	f.host.router = router
	if f.host.shouldRoute("restart the nginx service on the staging box") {
		t.Fatal("a session with one workflow type must not ask the classifier")
	}
}

// classifierServer is an OpenAI-compatible provider whose model routes every
// request to pick.
func classifierServer(t *testing.T, pick string) string {
	t.Helper()
	reply, err := json.Marshal(map[string]any{"choices": []any{map[string]any{
		"finish_reason": "stop",
		"message":       map[string]any{"role": "assistant", "content": `{"answers":[{"question":"workflow","answer":"` + pick + `","sure":true,"reason":"it logs in to a server"}]}`},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(reply); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// startRouted starts a run the way a frontend does, through Core, with a
// classifier that answers ops.
func startRouted(t *testing.T, mutate func(*Task)) (*Run, *testkit.ACPHost) {
	t.Helper()
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	config, err := json.Marshal(map[string]any{
		"providers": map[string]any{"router": map[string]any{"baseURL": classifierServer(t, "ops")}},
		"roles":     map[string]any{"classifier": []string{"router/small"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelConfig(config); err != nil {
		t.Fatal(err)
	}
	// It would start an agent of its own, and these tests look at the last one.
	if err := store.Set(LearnSetting, "false"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret(settings.ProviderSecretName("router"), "test-key"); err != nil {
		t.Fatal(err)
	}
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: time.Millisecond})
	c, err := New(WithAgentDir(dir), WithSettings(store), WithStarter(starter.Starter()), WithCancelGrace(500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	task := Task{Text: "i want you to ssh into root@router.example", Cwd: testkit.GitRepo(t), Interactive: true}
	if mutate != nil {
		mutate(&task)
	}
	run, err := c.StartRun(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 20*time.Second, func() bool { return len(starter.Fake().Prompts()) > 0 }, "the first message to reach an agent")
	return run, starter
}

func TestTheFirstMessageMovesTheSessionToTheWorkflowItFits(t *testing.T) {
	run, starter := startRouted(t, nil)
	if got := run.State().Workflow.WorkflowType; got != ops.Name {
		t.Fatalf("workflow type = %q, want ops", got)
	}
	sessions := starter.Fake().NewSessions()
	last := sessions[len(sessions)-1].Meta
	if last == nil || last.Antigravity == nil || !strings.Contains(last.Antigravity.SystemPrompt.Append, "# Ops workflow") {
		t.Fatalf("the session answering the message does not have the ops prompt: %+v", last)
	}
	if starter.Starts() != 2 {
		t.Fatalf("agent processes = %d, want a new one so the model gets the ops tool list", starter.Starts())
	}
	if got := run.Checkpoint().WorkflowType; got != ops.Name {
		t.Fatalf("checkpoint workflow type = %q, want ops so a resume returns to it", got)
	}
	if got := run.State().Status; got == StatusFailed {
		t.Fatal("stopping the first agent process marked the run failed")
	}
	// The frontend learns the starting type and then the switch.
	var seen []string
	timeout := time.After(10 * time.Second)
	for len(seen) < 2 {
		select {
		case event := <-run.Events():
			if info, ok := event.Data.(WorkflowInfo); ok {
				seen = append(seen, info.Title)
			}
		case <-timeout:
			t.Fatalf("workflow updates = %v, want Coding then Ops", seen)
		}
	}
	if !slices.Equal(seen, []string{"Coding", "Ops"}) {
		t.Fatalf("workflow updates = %v", seen)
	}
}

func TestTheFirstMessageStaysWhereTheCallerPutIt(t *testing.T) {
	for name, mutate := range map[string]func(*Task){
		"a chosen type":   func(task *Task) { task.WorkflowType = TypeCoding },
		"nobody watching": func(task *Task) { task.Interactive = false },
	} {
		t.Run(name, func(t *testing.T) {
			run, _ := startRouted(t, mutate)
			if got := run.State().Workflow.WorkflowType; got != TypeCoding {
				t.Fatalf("workflow type = %q, want coding", got)
			}
		})
	}
}

func TestASessionCanStartInOps(t *testing.T) {
	run, starter := startRouted(t, func(task *Task) { task.WorkflowType = ops.Name })
	if got := run.State().Workflow.WorkflowType; got != ops.Name {
		t.Fatalf("workflow type = %q, want ops", got)
	}
	if prompts := starter.Fake().Prompts(); len(prompts) != 1 {
		t.Fatalf("prompts = %d, want the message once", len(prompts))
	}
}

func TestSwitchingMidRunStopsItAndCarriesTheRequest(t *testing.T) {
	driver := withOpsType(t)
	answers := &selectAnswerer{prefix: "Stop, and continue"}
	f := newFixture(t, func(opts *Options) { opts.HasUI = true; opts.TypeChosen = true; opts.Events = answers.sink })
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	if err := f.host.Start("ssh into the router"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return f.host.sess.state().Live }, "the coding run to start")

	if err := f.host.Input(t.Context(), "/switch-workflow ops", DeliverAsSteer); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { inputs, _ := driver.snapshot(); return len(inputs) == 1 }, "the request to reach ops")
	if inputs, _ := driver.snapshot(); inputs[0] != "ssh into the router" {
		t.Fatalf("ops received %q", inputs[0])
	}
	if f.host.sess.state().Live {
		t.Fatal("the coding run is still live")
	}
	if shown := answers.shown(); len(shown) != 1 || !strings.Contains(shown[0], "Coding is still working") {
		t.Fatalf("questions = %q", shown)
	}
}

func TestTheWorkflowSettingOffersEveryType(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, typ := range Types() {
		if err := store.Set("default.workflow", typ.Name); err != nil {
			t.Errorf("default.workflow = %s: %v", typ.Name, err)
		}
	}
}

// The carried conversation is read with every turn of the new session, so it
// stays small however long the old one was.
func TestTheCarriedConversationStaysSmall(t *testing.T) {
	var c conversation
	for i := range 20 {
		c.asked(fmt.Sprintf("request %d %s", i, strings.Repeat("r", 5000)))
		c.said(strings.Repeat("a", 9000))
		c.answered()
	}
	text := c.render()
	if len(text) > conversationBudget || strings.Contains(text, "request 15 ") || !strings.Contains(text, "request 19 ") {
		t.Fatalf("carried %d bytes, want the latest exchanges within %d", len(text), conversationBudget)
	}
}
