package core_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newCore(t *testing.T, starter *testkit.ACPHost, opts ...core.Option) *core.Core {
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
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func waitEvent(t *testing.T, run *core.Run, timeout time.Duration, what string, match func(core.Event) bool) core.Event {
	t.Helper()
	return testkit.WaitEvent(t, run.Events(), timeout, what, func(event core.Event) string { return event.Type }, match)
}

func eventType(kind string) func(core.Event) bool {
	return func(event core.Event) bool { return event.Type == kind }
}

func executeRun(t *testing.T, starter *testkit.ACPHost, opts ...core.Option) (*core.Run, *testkit.FakeACP, *testkit.Errors) {
	t.Helper()
	script, errs := testkit.ProbeScript(5*time.Millisecond, "call-exec", starter)
	starter.SetScript(script)
	c := newCore(t, starter, opts...)
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	fake := starter.Fake()
	if fake == nil {
		t.Fatal("fake agent was not started")
	}
	testkit.WaitFor(t, 20*time.Second, func() bool {
		return len(fake.NewSessions()) >= 2 && len(fake.Prompts()) >= 2
	}, "the execute stage")
	if err := errs.First(); err != nil {
		t.Fatal(err)
	}
	return run, fake, errs
}

func TestLifecycle(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	c := newCore(t, starter)
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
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
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	c := newCore(t, starter)
	ctx, cancel := context.WithCancel(context.Background())
	run, err := c.StartRun(ctx, core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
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
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 2 * time.Second})
	c := newCore(t, starter)
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	waitEvent(t, run, 5*time.Second, "turn_start", eventType("turn_start"))
	fake := starter.Fake()
	if fake == nil {
		t.Fatal("fake agent not started")
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return fake.ActivePrompts() == 1 }, "the running prompt")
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

func TestWorkflowErrorKeepsRunActive(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{
		Delay: 5 * time.Millisecond,
		ToolCalls: []acp.ToolCall{
			{ToolCallID: "call-native", Name: "run_command", Kind: acp.ToolKindExecute, Status: acp.ToolStatusInProgress},
		},
	})
	c := newCore(t, starter)
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	event := waitEvent(t, run, 10*time.Second, "workflow error", eventType("error"))
	if got := run.State().Status; got == core.StatusFailed {
		t.Fatalf("status = %q, want a workflow error to leave the run active", got)
	}
	if _, ok := event.Data.(core.ErrorData); !ok {
		t.Fatalf("error data = %T, want workflow.ErrorData", event.Data)
	}
}

func TestUnknownRun(t *testing.T) {
	starter := testkit.NewACPHost()
	c := newCore(t, starter)
	if _, err := c.Run("missing"); err == nil {
		t.Fatal("expected an error for an unknown run")
	} else if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestStartRunAfterClose(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: time.Millisecond})
	c := newCore(t, starter)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	run, err := c.StartRun(ctx, core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if run != nil {
		t.Fatalf("run = %v, want nil", run)
	}
	if err != core.ErrClosed {
		t.Fatalf("error = %v, want ErrClosed", err)
	}
}

func TestModels(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: time.Millisecond})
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
	starter := testkit.NewACPHost()
	run, fake, _ := executeRun(t, starter)
	event := waitEvent(t, run, 10*time.Second, "permission_request", eventType("permission_request"))
	prompt, ok := event.Data.(agent.PermissionPrompt)
	if !ok {
		t.Fatalf("permission data = %T", event.Data)
	}
	if err := run.RespondPermission(prompt.RequestID, "allow-once"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(fake.Outcomes()) > 0 }, "the permission outcome")
	testkit.WaitFor(t, 5*time.Second, func() bool {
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
	starter := testkit.NewACPHost()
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
	testkit.WaitFor(t, 10*time.Second, func() bool {
		ext.mu.Lock()
		consulted := ext.consult
		ext.mu.Unlock()
		mu.Lock()
		decided := len(order)
		mu.Unlock()
		return consulted > 0 && decided > 0
	}, "the extension and user policies")
	testkit.WaitFor(t, 5*time.Second, func() bool {
		outcomes := fake.Outcomes()
		return len(outcomes) > 0 && outcomes[len(outcomes)-1].OptionID == "allow-once"
	}, "the allowed permission outcome")
	if ext.count() == 0 {
		t.Fatal("extension OnEvent was not invoked")
	}
	mu.Lock()
	seen := append([]string(nil), order...)
	mu.Unlock()
	if len(seen) == 0 || seen[0] != "user" {
		t.Fatalf("user policy order = %v", seen)
	}
	for _, name := range seen {
		if name != "user" {
			t.Fatalf("user policy order = %v", seen)
		}
	}
	ext.mu.Lock()
	asked := append([]string(nil), ext.asked...)
	ext.mu.Unlock()
	if len(asked) == 0 || asked[0] != "extension" {
		t.Fatalf("extension order = %v", asked)
	}
	for _, name := range asked {
		if name != "extension" {
			t.Fatalf("extension order = %v", asked)
		}
	}
	if got := run.State().Status; got == core.StatusClosed {
		t.Fatal("run closed unexpectedly")
	}
}

func TestSetModelAndEffort(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 2 * time.Second})
	c := newCore(t, starter)
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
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
	testkit.WaitFor(t, 5*time.Second, func() bool {
		seen := map[string]string{}
		for _, call := range fake.ConfigCalls() {
			seen[call.ConfigID] = call.Value
		}
		if seen["thought_level"] != "medium" {
			return false
		}
		for _, call := range fake.ModelCalls() {
			if call.ModelID == "gemini-4-neon-low" {
				return true
			}
		}
		return seen["model"] == "gemini-4-neon-low"
	}, "the model and effort calls")
}

func TestWithoutAntigravityGatesTheRegistry(t *testing.T) {
	c, err := core.New(core.WithAgentDir(t.TempDir()), core.WithoutAntigravity())
	if err != nil {
		t.Fatalf("core.New with antigravity off: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	reg := c.Registry(spec.ModelConfig{})
	if !reg.Policy().DisableAntigravity {
		t.Fatal("registry policy does not disable antigravity")
	}
	_, _, err = reg.Resolve("antigravity/gemini-3-pro")
	if err == nil {
		t.Fatal("Resolve(antigravity model) succeeded, want a policy refusal")
	}
	if !strings.Contains(err.Error(), "antigravity") {
		t.Fatalf("Resolve error = %v, want an antigravity refusal", err)
	}

	// The same policy keeps acp providers away from deployments that ask for it.
	off, err := core.New(core.WithAgentDir(t.TempDir()), core.WithoutACP())
	if err != nil {
		t.Fatalf("core.New with acp off: %v", err)
	}
	t.Cleanup(func() { _ = off.Close(context.Background()) })
	acpReg := off.Registry(spec.ModelConfig{Providers: map[string]spec.Provider{
		"my-agent": {Kind: spec.ProviderKindACP, Command: "/usr/local/bin/agent"},
	}})
	if !acpReg.Policy().DisableACP {
		t.Fatal("registry policy does not disable acp")
	}
	if _, _, err := acpReg.Resolve("my-agent/default"); err == nil {
		t.Fatal("Resolve(acp model) succeeded, want a policy refusal")
	} else if !strings.Contains(err.Error(), "acp") {
		t.Fatalf("Resolve error = %v, want an acp refusal", err)
	}
	// Antigravity stays available when only acp is off.
	if _, _, err := acpReg.Resolve("antigravity/gemini-3-pro"); err != nil {
		t.Fatalf("Resolve(antigravity model) with acp off: %v", err)
	}
}

func TestWithoutAntigravityFiltersAntigravityModels(t *testing.T) {
	c, err := core.New(
		core.WithAgentDir(t.TempDir()),
		core.WithLogger(slog.New(slog.DiscardHandler)),
		core.WithoutAntigravity(),
		core.WithProvider("zai", spec.Provider{Models: []string{"glm-5"}}),
	)
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	models, err := c.Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	found := false
	for _, model := range models {
		if strings.HasPrefix(model.ID, "antigravity/") {
			t.Fatalf("Models lists antigravity model %q", model.ID)
		}
		if model.ID == "zai/glm-5" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Models = %+v, want the user model", models)
	}
}

func TestWithHomeSetsTheDriverProcessEnv(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	inner := starter.Starter()
	var mu sync.Mutex
	var envs [][]string
	capture := func(ctx context.Context, cfg acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		mu.Lock()
		envs = append(envs, append([]string(nil), cfg.Env...))
		mu.Unlock()
		return inner(ctx, cfg, args)
	}
	home := t.TempDir()
	c := newCore(t, starter, core.WithHome(home), core.WithStarter(capture))
	if _, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(envs) > 0
	}, "the driver process env")
	mu.Lock()
	env := envs[0]
	mu.Unlock()
	if got := envValue(env, "HOME"); got != home {
		t.Fatalf("HOME = %q, want %q", got, home)
	}
	configHome := envValue(env, "XDG_CONFIG_HOME")
	if want := filepath.Join(home, ".config"); configHome != want {
		t.Fatalf("XDG_CONFIG_HOME = %q, want %q", configHome, want)
	}
}

func TestWithoutHomeLeavesTheDriverEnvAlone(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	if err := os.Unsetenv("XDG_CONFIG_HOME"); err != nil {
		t.Fatalf("unset XDG_CONFIG_HOME: %v", err)
	}
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	inner := starter.Starter()
	var mu sync.Mutex
	var envs [][]string
	capture := func(ctx context.Context, cfg acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		mu.Lock()
		envs = append(envs, append([]string(nil), cfg.Env...))
		mu.Unlock()
		return inner(ctx, cfg, args)
	}
	c := newCore(t, starter, core.WithStarter(capture))
	if _, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(envs) > 0
	}, "the driver process env")
	mu.Lock()
	env := envs[0]
	mu.Unlock()
	if got := envValue(env, "HOME"); got == "" {
		t.Fatalf("HOME is missing from %v", env)
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "XDG_CONFIG_HOME=") {
			t.Fatalf("XDG_CONFIG_HOME was injected into %v", env)
		}
	}
}

func envValue(env []string, key string) string {
	for _, entry := range env {
		if before, after, ok := strings.Cut(entry, "="); ok && before == key {
			return after
		}
	}
	return ""
}

func resumeCore(t *testing.T, starter *testkit.ACPHost, agentDir string) *core.Core {
	t.Helper()
	c, err := core.New(
		core.WithAgentDir(agentDir),
		core.WithStarter(starter.Starter()),
		core.WithLogger(slog.New(slog.DiscardHandler)),
		core.WithCancelGrace(500*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func countDirs(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() {
			count++
		}
	}
	return count
}

func TestResumeRunReattachesTheSession(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	agentDir := t.TempDir()
	cwd := testkit.GitRepo(t)
	first := resumeCore(t, starter, agentDir)
	run, err := first.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint core.Checkpoint
	testkit.WaitFor(t, 20*time.Second, func() bool {
		checkpoint = run.Checkpoint()
		return checkpoint.WorkflowRunID != "" && checkpoint.SessionID != ""
	}, "the workflow checkpoint")
	if !strings.HasPrefix(checkpoint.WorkflowRunID, "run-") {
		t.Fatalf("workflow run id = %q", checkpoint.WorkflowRunID)
	}
	if len(checkpoint.Entries) == 0 {
		t.Fatal("checkpoint has no entries")
	}
	if err := run.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	runsDir := filepath.Join(agentDir, "workflows", "workflow", "runs")
	before := countDirs(t, runsDir)
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond, KnownSessions: []string{checkpoint.SessionID}})
	second := resumeCore(t, starter, agentDir)
	resumed, err := second.StartRun(context.Background(), core.Task{
		Cwd:    cwd,
		Resume: &core.Resume{SessionID: checkpoint.SessionID, Entries: checkpoint.Entries},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := resumed.Checkpoint().SessionID; got != checkpoint.SessionID {
		t.Fatalf("resumed session = %q, want %q", got, checkpoint.SessionID)
	}
	if after := countDirs(t, runsDir); after != before {
		t.Fatalf("workflow runs = %d, want %d", after, before)
	}
	fake := starter.Fake()
	if fake == nil {
		t.Fatal("fake agent was not started")
	}
	resumes := fake.Resumes()
	if len(resumes) != 1 || resumes[0].SessionID != checkpoint.SessionID {
		t.Fatalf("resume calls = %+v, want %q", resumes, checkpoint.SessionID)
	}
}

func TestResumeRunFallsBackToANewSession(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	agentDir := t.TempDir()
	cwd := testkit.GitRepo(t)
	c := resumeCore(t, starter, agentDir)
	run, err := c.StartRun(context.Background(), core.Task{
		Cwd:    cwd,
		Resume: &core.Resume{SessionID: "session-unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := run.Checkpoint().SessionID; got == "" || got == "session-unknown" {
		t.Fatalf("session = %q, want a fresh session", got)
	}
}

func TestStartRunRejectsEmptyTaskWithoutResume(t *testing.T) {
	starter := testkit.NewACPHost()
	c := resumeCore(t, starter, t.TempDir())
	_, err := c.StartRun(context.Background(), core.Task{Text: "   "})
	if err == nil {
		t.Fatal("empty task was accepted")
	}
	if !errors.Is(err, core.ErrEmptyTask) {
		t.Fatalf("error = %v, want ErrEmptyTask", err)
	}
}

func TestCheckpointWorkflowTypeJSON(t *testing.T) {
	var legacy core.Checkpoint
	if err := json.Unmarshal([]byte(`{"sessionId":"sess","stage":0,"live":false}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.WorkflowType != "" {
		t.Fatalf("legacy workflowType = %q, want empty", legacy.WorkflowType)
	}
	raw, err := json.Marshal(core.Checkpoint{SessionID: "sess", WorkflowType: "coding"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded core.Checkpoint
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.WorkflowType != "coding" {
		t.Fatalf("decoded workflowType = %q, want coding", decoded.WorkflowType)
	}
	task, err := json.Marshal(core.Task{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(task, []byte("workflowType")) {
		t.Fatalf("empty task = %s, want no workflowType", task)
	}
}

func TestStartRunRejectsUnknownWorkflowType(t *testing.T) {
	starter := testkit.NewACPHost()
	c := resumeCore(t, starter, t.TempDir())
	_, err := c.StartRun(context.Background(), core.Task{
		Text:         "Ship the parser rewrite",
		Cwd:          testkit.GitRepo(t),
		WorkflowType: "nope",
	})
	if !errors.Is(err, core.ErrUnknownType) {
		t.Fatalf("error = %v, want ErrUnknownType", err)
	}
	if runs := c.Runs(); len(runs) != 0 {
		t.Fatalf("runs = %d, want none", len(runs))
	}
}

func TestStartRunDefaultsWorkflowTypeToCoding(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	c := resumeCore(t, starter, t.TempDir())
	run, err := c.StartRun(context.Background(), core.Task{
		Text: "Ship the parser rewrite",
		Cwd:  testkit.GitRepo(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := run.State().Workflow.WorkflowType; got != core.TypeCoding {
		t.Fatalf("state workflowType = %q, want %q", got, core.TypeCoding)
	}
	if got := run.Checkpoint().WorkflowType; got != core.TypeCoding {
		t.Fatalf("checkpoint workflowType = %q, want %q", got, core.TypeCoding)
	}
}

func TestStartRunUnknownWorkflowTypeCreatesNothing(t *testing.T) {
	starter := testkit.NewACPHost()
	agentDir := t.TempDir()
	c, err := core.New(
		core.WithAgentDir(agentDir),
		core.WithStarter(starter.Starter()),
		core.WithLogger(slog.New(slog.DiscardHandler)),
		core.WithCancelGrace(500*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	_, err = c.StartRun(context.Background(), core.Task{
		Text:         "Ship the parser rewrite",
		Cwd:          testkit.GitRepo(t),
		WorkflowType: "nope",
	})
	if !errors.Is(err, core.ErrUnknownType) {
		t.Fatalf("error = %v, want ErrUnknownType", err)
	}
	if starter.Fake() != nil {
		t.Fatal("a runtime was started for an unknown workflow type")
	}
}
