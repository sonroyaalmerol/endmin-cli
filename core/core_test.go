package core_test

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-agy/core"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
)

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	git(t, dir, "-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "init")
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func newCore(t *testing.T, starter *acptest.Host, opts ...core.Option) *core.Core {
	t.Helper()
	base := []core.Option{
		core.WithAgentDir(t.TempDir()),
		core.WithStarter(starter.Starter()),
		core.WithLogger(slog.New(slog.DiscardHandler)),
		core.WithCancelGrace(500 * time.Millisecond),
	}
	c, err := core.New(append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func waitEvent(t *testing.T, run *core.Run, timeout time.Duration, what string, match func(core.Event) bool) core.Event {
	t.Helper()
	deadline := time.After(timeout)
	var seen []string
	for {
		select {
		case event, ok := <-run.Events():
			if !ok {
				t.Fatalf("events closed while waiting for %s; seen %v", what, seen)
			}
			seen = append(seen, event.Type)
			if match(event) {
				return event
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s; seen %v", what, seen)
		}
	}
}

func eventType(kind string) func(core.Event) bool {
	return func(event core.Event) bool { return event.Type == kind }
}

func promptText(p acp.PromptParams) string {
	var parts []string
	for _, block := range p.Prompt {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func bridgeFrom(sessions []acp.NewSessionParams) (string, string, bool) {
	if len(sessions) == 0 {
		return "", "", false
	}
	params := sessions[len(sessions)-1]
	for _, server := range params.McpServers {
		if server.Name != "mwp" {
			continue
		}
		path := ""
		for i, arg := range server.Args {
			if arg == "--socket" && i+1 < len(server.Args) {
				path = server.Args[i+1]
			}
		}
		token := ""
		for _, env := range server.Env {
			if env.Name == "SNRY_AGY_BRIDGE_TOKEN" {
				token = env.Value
			}
		}
		return path, token, path != "" && token != ""
	}
	return "", "", false
}

type hookErrors struct {
	mu     sync.Mutex
	errors []error
}

func (h *hookErrors) add(err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	h.errors = append(h.errors, err)
	h.mu.Unlock()
}

func (h *hookErrors) first() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.errors) == 0 {
		return nil
	}
	return h.errors[0]
}

func stageScript(t *testing.T, starter *acptest.Host) (acptest.Script, *hookErrors) {
	t.Helper()
	errs := &hookErrors{}
	script := acptest.Script{
		Delay: 5 * time.Millisecond,
		Permission: &acp.PermissionRequest{
			ToolCall: acp.ToolCallUpdate{ToolCallID: "call-exec", Name: "custom_tool", Kind: acp.ToolKindOther},
		},
	}
	script.PromptHook = func(ctx context.Context, prompt acp.PromptParams) {
		if !strings.Contains(promptText(prompt), "MWP Research (") {
			return
		}
		fake := starter.Fake()
		if fake == nil {
			return
		}
		path, token, ok := bridgeFrom(fake.NewSessions())
		if !ok {
			return
		}
		result, err := acptest.CallBridge(ctx, path, token, "mwp_control", map[string]any{"stage": "execute", "brief": "permission probe"})
		if err != nil {
			errs.add(err)
			return
		}
		if result.IsError {
			errs.add(&bridgeError{text: result.Text})
		}
	}
	return script, errs
}

type bridgeError struct {
	text string
}

func (e *bridgeError) Error() string {
	return "bridge: " + e.text
}

func executeRun(t *testing.T, starter *acptest.Host, opts ...core.Option) (*core.Run, *acptest.Fake, *hookErrors) {
	t.Helper()
	script, errs := stageScript(t, starter)
	starter.SetScript(script)
	c := newCore(t, starter, opts...)
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: gitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	fake := starter.Fake()
	if fake == nil {
		t.Fatal("fake agent was not started")
	}
	waitFor(t, 20*time.Second, func() bool {
		return len(fake.NewSessions()) >= 2 && len(fake.Prompts()) >= 2
	}, "the execute stage")
	if err := errs.first(); err != nil {
		t.Fatal(err)
	}
	return run, fake, errs
}

func TestLifecycle(t *testing.T) {
	starter := acptest.NewHost()
	starter.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	c := newCore(t, starter)
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: gitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	if run.ID() == "" {
		t.Fatal("run has no id")
	}
	stage := waitEvent(t, run, 5*time.Second, "stage_update", eventType("stage_update"))
	if stage.RunID != run.ID() {
		t.Fatalf("event run id = %q, want %q", stage.RunID, run.ID())
	}
	waitEvent(t, run, 5*time.Second, "turn_start", eventType("turn_start"))
	turnEnd := waitEvent(t, run, 5*time.Second, "turn_end", eventType("turn_end"))
	data, ok := turnEnd.Data.(agent.TurnEnd)
	if !ok {
		t.Fatalf("turn_end data = %T", turnEnd.Data)
	}
	if data.StopReason != acp.StopEndTurn {
		t.Fatalf("stop reason = %q, want end_turn", data.StopReason)
	}
	if got := run.State().Workflow.StageName; got != "research" {
		t.Fatalf("stage name = %q, want research", got)
	}
	loaded, err := c.Run(run.ID())
	if err != nil || loaded != run {
		t.Fatalf("Run(%q) = %v, %v", run.ID(), loaded, err)
	}
	if got := len(c.Runs()); got != 1 {
		t.Fatalf("runs = %d, want 1", got)
	}
	if err := run.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := run.State().Status; got != core.StatusClosed {
		t.Fatalf("status = %q, want closed", got)
	}
}

func TestStartRunSurvivesRequestContext(t *testing.T) {
	starter := acptest.NewHost()
	starter.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	c := newCore(t, starter)
	ctx, cancel := context.WithCancel(context.Background())
	run, err := c.StartRun(ctx, core.Task{Text: "Ship the parser rewrite", Cwd: gitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	turnEnd := waitEvent(t, run, 5*time.Second, "turn_end", eventType("turn_end"))
	data, ok := turnEnd.Data.(agent.TurnEnd)
	if !ok {
		t.Fatalf("turn_end data = %T", turnEnd.Data)
	}
	if data.StopReason != acp.StopEndTurn {
		t.Fatalf("stop reason = %q, want end_turn", data.StopReason)
	}
}

func TestAbortCancelsTurn(t *testing.T) {
	starter := acptest.NewHost()
	starter.SetScript(acptest.Script{Delay: 2 * time.Second})
	c := newCore(t, starter)
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: gitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	waitEvent(t, run, 5*time.Second, "turn_start", eventType("turn_start"))
	fake := starter.Fake()
	if fake == nil {
		t.Fatal("fake agent not started")
	}
	waitFor(t, 5*time.Second, func() bool { return fake.ActivePrompts() == 1 }, "the running prompt")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := run.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	turnEnd := waitEvent(t, run, 5*time.Second, "turn_end", eventType("turn_end"))
	data, ok := turnEnd.Data.(agent.TurnEnd)
	if !ok {
		t.Fatalf("turn_end data = %T", turnEnd.Data)
	}
	if data.StopReason != acp.StopCancelled {
		t.Fatalf("stop reason = %q, want cancelled", data.StopReason)
	}
}

func TestUnknownRun(t *testing.T) {
	starter := acptest.NewHost()
	c := newCore(t, starter)
	if _, err := c.Run("missing"); err == nil {
		t.Fatal("expected an error for an unknown run")
	} else if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestModels(t *testing.T) {
	starter := acptest.NewHost()
	starter.SetScript(acptest.Script{Delay: time.Millisecond})
	c := newCore(t, starter)
	models, err := c.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) == 0 || models[0].ID == "" {
		t.Fatalf("models = %+v", models)
	}
}

func TestPermissionRoundTrip(t *testing.T) {
	starter := acptest.NewHost()
	run, fake, _ := executeRun(t, starter)
	event := waitEvent(t, run, 10*time.Second, "permission_request", eventType("permission_request"))
	prompt, ok := event.Data.(agent.PermissionPrompt)
	if !ok {
		t.Fatalf("permission data = %T", event.Data)
	}
	if err := run.RespondPermission(prompt.RequestID, "allow-once"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return len(fake.Outcomes()) > 0 }, "the permission outcome")
	waitFor(t, 5*time.Second, func() bool {
		for _, outcome := range fake.Outcomes() {
			if outcome.Outcome == acp.PermissionSelected && outcome.OptionID == "allow-once" {
				return true
			}
		}
		return false
	}, "the allow-once outcome")
}

type recordingExtension struct {
	mu      sync.Mutex
	events  []string
	asked   []string
	decide  agent.Decision
	consult int
}

func (e *recordingExtension) Name() string {
	return "recording"
}

func (e *recordingExtension) OnEvent(event core.Event) {
	e.mu.Lock()
	e.events = append(e.events, event.Type)
	e.mu.Unlock()
}

func (e *recordingExtension) PermissionPolicy() agent.PermissionPolicy {
	return agent.PolicyFunc(func(ctx context.Context, req agent.PermissionRequest) (agent.Decision, error) {
		e.mu.Lock()
		e.consult++
		e.asked = append(e.asked, "extension")
		e.mu.Unlock()
		return e.decide, nil
	})
}

func (e *recordingExtension) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.events)
}

func TestExtensionPolicyChain(t *testing.T) {
	starter := acptest.NewHost()
	ext := &recordingExtension{decide: agent.Decision{Verdict: agent.VerdictDefer}}
	var mu sync.Mutex
	var order []string
	user := agent.PolicyFunc(func(ctx context.Context, req agent.PermissionRequest) (agent.Decision, error) {
		mu.Lock()
		order = append(order, "user")
		mu.Unlock()
		return agent.Decision{Verdict: agent.VerdictAllow}, nil
	})
	run, fake, _ := executeRun(t, starter, core.WithExtension(ext), core.WithPolicy(user))
	waitFor(t, 10*time.Second, func() bool {
		ext.mu.Lock()
		consulted := ext.consult
		ext.mu.Unlock()
		mu.Lock()
		decided := len(order)
		mu.Unlock()
		return consulted > 0 && decided > 0
	}, "the extension and user policies")
	waitFor(t, 5*time.Second, func() bool {
		outcomes := fake.Outcomes()
		return len(outcomes) > 0 && outcomes[len(outcomes)-1].OptionID == "allow-once"
	}, "the allowed permission outcome")
	if ext.count() == 0 {
		t.Fatal("extension OnEvent was not invoked")
	}
	mu.Lock()
	seen := append([]string(nil), order...)
	mu.Unlock()
	if len(seen) != 1 || seen[0] != "user" {
		t.Fatalf("user policy order = %v", seen)
	}
	ext.mu.Lock()
	asked := append([]string(nil), ext.asked...)
	ext.mu.Unlock()
	if len(asked) != 1 || asked[0] != "extension" {
		t.Fatalf("extension order = %v", asked)
	}
	if got := run.State().Status; got == core.StatusClosed {
		t.Fatal("run closed unexpectedly")
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestSetModelAndEffort(t *testing.T) {
	starter := acptest.NewHost()
	starter.SetScript(acptest.Script{Delay: 2 * time.Second})
	c := newCore(t, starter)
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: gitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	fake := starter.Fake()
	if fake == nil {
		t.Fatal("fake agent not started")
	}
	waitEvent(t, run, 5*time.Second, "turn_start", eventType("turn_start"))
	if err := run.SetModel(context.Background(), "gemini-4-neon-low"); err != nil {
		t.Fatal(err)
	}
	if err := run.SetEffort(context.Background(), "medium"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		seen := map[string]string{}
		for _, call := range fake.ConfigCalls() {
			seen[call.ConfigID] = call.Value
		}
		return seen["model"] == "gemini-4-neon-low" && seen["thought_level"] == "medium"
	}, "the model and effort config calls")
}
