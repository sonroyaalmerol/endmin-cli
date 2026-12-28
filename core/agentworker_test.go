package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

const workerReport = "## Changes\nnone\n\n## Checks\nnone\n"

// workerFixture runs an agent loop against a fake agy. log is what the process
// writes to its log file; empty leaves the file out.
type workerFixture struct {
	host  *Host
	agy   *testkit.ACPHost
	log   string
	start acp.Config
}

func newWorkerFixture(t *testing.T, script testkit.Script) *workerFixture {
	t.Helper()
	f := &workerFixture{agy: testkit.NewACPHost(), log: "started\n"}
	f.agy.SetScript(script)
	starter := func(ctx context.Context, cfg acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		f.start = cfg
		if f.log != "" {
			if err := os.WriteFile(cfg.LogFile, []byte(f.log), 0o600); err != nil {
				t.Error(err)
			}
		}
		return f.agy.Starter()(ctx, cfg, args)
	}
	c, err := New(WithAgentDir(t.TempDir()), WithStarter(starter), WithAgyPath(filepath.Join(testkit.WriteAgyStub(t), "agy")), WithHome(t.TempDir()), WithCancelGrace(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	main := newFixture(t, nil)
	f.host = main.host
	f.host.fallbackWait = time.Millisecond
	cfg, err := c.modelConfigOrFile()
	if err != nil {
		t.Fatal(err)
	}
	f.host.opts.Runtimes = &runtimeManager{core: c, reg: c.registry(cfg), runID: "main", cwd: main.host.opts.Cwd}
	return f
}

func (f *workerFixture) run(t *testing.T) (spec.StageOutput, error) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.host.opts.Cwd, "app.env"), []byte(envFile), 0o600); err != nil {
		t.Fatal(err)
	}
	return f.host.runAgentLoop(t.Context(), "antigravity/gemini-x", &toolloop.Loop{
		Client: f.host.client(), Stage: spec.StageImplement, SystemPrompt: prompt.Content("Be brief."), Prompt: "Change the port.",
		Workspace: f.host.opts.Cwd, Builtins: []string{toolloop.ReadFileToolName}, Gate: toolloop.AllowAll, Deadline: 20 * time.Second,
	})
}

// call uses the worker's tools the way its agent process would.
func (f *workerFixture) call(ctx context.Context, t *testing.T, tool string, args map[string]any) string {
	path, token, ok := testkit.BridgeFrom(f.agy.Fake().NewSessions())
	if !ok {
		t.Error("the worker's session has no tool server")
		return ""
	}
	result, err := testkit.CallBridge(ctx, path, token, tool, args)
	if err != nil {
		t.Error(err)
	}
	return result.Text
}

func TestAnAgentWorkerGetsTheLoopsToolsAndNothingElse(t *testing.T) {
	var f *workerFixture
	var read string
	prompts := 0
	f = newWorkerFixture(t, testkit.Script{PromptHook: func(ctx context.Context, _ acp.PromptParams) {
		prompts++
		if prompts == 1 {
			read = f.call(ctx, t, toolloop.ReadFileToolName, map[string]any{"path": "app.env"})
			return // ends its turn without a report
		}
		f.call(ctx, t, toolloop.SubmitToolName, map[string]any{"markdown": workerReport, "outcome": "done"})
	}})
	output, err := f.run(t)
	if err != nil || output.Outcome != spec.OutcomeDone || strings.TrimSpace(output.Markdown) != strings.TrimSpace(workerReport) {
		t.Fatalf("output = %+v, %v", output, err)
	}
	if strings.Contains(read, "tr0ub4dor") || !strings.Contains(read, "DB_PASSWORD="+held(t, read, "db_password")) {
		t.Fatalf("the worker read %q", read)
	}
	if prompts != 2 {
		t.Fatalf("prompted %d times, want a reminder to hand in the report", prompts)
	}
	definition, err := os.ReadFile(filepath.Join(f.start.GeminiDir, "config", "agents", f.start.Agent, "agent.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tools: []", "name: endmin-implement", "read_file: {eager: true}", "worker_wait: {eager: true}"} {
		if !strings.Contains(string(definition), want) {
			t.Errorf("the agent definition lacks %q:\n%s", want, definition)
		}
	}
	if strings.Contains(string(definition), `"path"`) {
		t.Errorf("the agent definition repeats schemas agy shows the model itself:\n%s", definition)
	}
	if strings.Contains(string(definition), AskUserToolName) || f.start.Agent == agent.AgyAgentName {
		t.Errorf("the worker shares the main session's definition or has a tool its loop has not:\n%s", definition)
	}
}

type workerMetricCall struct {
	name  string
	attrs metrics.Attrs
}

type workerSink struct {
	mu    sync.Mutex
	calls []workerMetricCall
}

func (s *workerSink) IncCounter(name, _ string, _ float64, attrs metrics.Attrs) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, workerMetricCall{name: name, attrs: attrs})
}

func (s *workerSink) recorded() []workerMetricCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func (s *workerSink) ObserveHistogram(string, string, float64, metrics.Attrs) {}
func (s *workerSink) SetGauge(string, string, float64, metrics.Attrs)         {}

func TestAnAgentWorkerUsageIsRecordedWithItsStageAndOperation(t *testing.T) {
	sink := &workerSink{}
	collector := metrics.NewCollector(metrics.WithSink(sink))
	var f *workerFixture
	f = newWorkerFixture(t, testkit.Script{PromptHook: func(ctx context.Context, p acp.PromptParams) {
		err := f.agy.Fake().Notify(acp.MethodSessionUpdate, map[string]any{
			"sessionId": p.SessionID,
			"update": map[string]any{
				"sessionUpdate": acp.UpdateUsage,
				"used":          500,
				"size":          200000,
				"_meta": map[string]any{
					"promptTokens":     500,
					"completionTokens": 40,
					"reasoningTokens":  10,
				},
			},
		})
		if err != nil {
			t.Error(err)
		}
		f.call(ctx, t, toolloop.SubmitToolName, map[string]any{"markdown": workerReport, "outcome": "done"})
	}})
	f.host.metrics = collector
	if _, err := f.run(t); err != nil {
		t.Fatal(err)
	}
	totals := collector.Snapshot().Totals
	if totals.Calls != 1 || totals.PromptTokens != 500 || totals.CompletionTokens != 40 || totals.ReasoningTokens != 10 {
		t.Fatalf("totals after one agent worker usage event = %+v, want 1 call with 500 prompt, 40 completion and 10 reasoning tokens", totals)
	}
	calls := sink.recorded()
	found := slices.ContainsFunc(calls, func(call workerMetricCall) bool {
		return call.name == metrics.NameTokenUsage && call.attrs.Operation == "agent_worker" && call.attrs.Stage == string(spec.StageImplement)
	})
	if !found {
		t.Fatalf("no %s series carried operation agent_worker and stage implement (sink calls: %+v)", metrics.NameTokenUsage, calls)
	}
}

func TestAnAgentWorkerTurnUsageIsRecordedWhenNoUpdateCarriedTokens(t *testing.T) {
	collector := metrics.NewCollector()
	var f *workerFixture
	f = newWorkerFixture(t, testkit.Script{
		Usage: &acp.PromptUsage{InputTokens: 300, CachedReadTokens: 1200, OutputTokens: 50, ThoughtTokens: 20},
		PromptHook: func(ctx context.Context, p acp.PromptParams) {
			err := f.agy.Fake().Notify(acp.MethodSessionUpdate, map[string]any{
				"sessionId": p.SessionID,
				"update": map[string]any{
					"sessionUpdate": acp.UpdateUsage,
					"used":          1500,
					"size":          200000,
					"_meta":         map[string]any{"promptTokens": 0, "completionTokens": 0},
				},
			})
			if err != nil {
				t.Error(err)
			}
			f.call(ctx, t, toolloop.SubmitToolName, map[string]any{"markdown": workerReport, "outcome": "done"})
		},
	})
	f.host.metrics = collector
	if _, err := f.run(t); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for collector.Snapshot().Totals.Calls == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	totals := collector.Snapshot().Totals
	if totals.Calls != 1 || totals.PromptTokens != 1500 || totals.CacheReadTokens != 1200 || totals.CompletionTokens != 50 || totals.ReasoningTokens != 20 {
		t.Fatalf("totals after an agent worker turn = %+v, want 1 call with 1500 prompt (1200 cached), 50 completion and 20 reasoning tokens", totals)
	}
}

func TestAnAgentWorkerThatIsNotRestrictedIsStopped(t *testing.T) {
	native := acp.ToolCall{ToolCallID: "1", Title: "run_command", Name: "run_command", Kind: acp.ToolKindExecute}
	for name, tc := range map[string]struct {
		log    string
		script testkit.Script
	}{
		"agy fell back to its default agent": {log: `Agent "endmin-implement" not found, falling back to default` + "\n"},
		"no log to tell":                     {},
		"it uses a tool of its own":          {log: "started\n", script: testkit.Script{ToolCalls: []acp.ToolCall{native}, Delay: 50 * time.Millisecond}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerFixture(t, tc.script)
			f.log = tc.log
			if _, err := f.run(t); !errors.Is(err, ErrAgentWorker) {
				t.Fatalf("err = %v, want ErrAgentWorker", err)
			}
		})
	}
}

func TestAnAgentWorkersPolicyAllowsItsServerOnly(t *testing.T) {
	policy := agentWorkerPolicy("endmin-review")
	decide := func(call acp.ToolCallUpdate) agent.Verdict {
		decision, err := policy.Decide(t.Context(), agent.PermissionRequest{Request: acp.PermissionRequest{ToolCall: call}})
		if err != nil {
			t.Fatal(err)
		}
		return decision.Verdict
	}
	mcp := func(server string) acp.ToolCallUpdate {
		return acp.ToolCallUpdate{Title: "MCP Tool read_file", Name: "call_mcp_tool", RawInput: json.RawMessage(`{"ServerName":"` + server + `","ToolName":"read_file"}`)}
	}
	if decide(mcp("endmin-review")) != agent.VerdictAllow {
		t.Error("its own server is refused")
	}
	for what, call := range map[string]acp.ToolCallUpdate{
		"another server": mcp("workflow"), "a native read": {Name: "view_file", Kind: acp.ToolKindRead}, "a shell": {Name: "run_command", Kind: acp.ToolKindExecute},
	} {
		if decide(call) != agent.VerdictReject {
			t.Errorf("%s is allowed", what)
		}
	}
}

func TestAnAgentWorkersBodyLeavesOutTheSchemasAgyShowsItself(t *testing.T) {
	eager := mcp.Tool{Name: "scout_read", Description: "Read.", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`), Meta: mcp.ToolMeta{AlwaysLoad: true}}
	hidden := mcp.Tool{Name: "rare_tool", Description: "Rare.", InputSchema: json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string"}}}`)}
	if text := describeTools([]mcp.Tool{eager}).String(); text != "" {
		t.Fatalf("eager tools were described again: %q", text)
	}
	text := describeTools([]mcp.Tool{eager, hidden}).String()
	if strings.Contains(text, "scout_read") || !strings.Contains(text, "rare_tool") || !strings.Contains(text, `"mode"`) {
		t.Fatalf("tool description = %q, want only the tool agy hides", text)
	}
}

func TestAnAgentWorkerRunsADeferredToolThroughTheLoopsGate(t *testing.T) {
	var f *workerFixture
	f = newWorkerFixture(t, testkit.Script{PromptHook: func(ctx context.Context, _ acp.PromptParams) {
		f.call(ctx, t, mcp.RunToolName, map[string]any{"name": toolloop.WriteToolName, "arguments": map[string]any{"path": "a"}})
		f.call(ctx, t, toolloop.SubmitToolName, map[string]any{"markdown": workerReport, "outcome": "done"})
	}})
	var gated []string
	_, err := f.host.runAgentLoop(t.Context(), "antigravity/gemini-x", &toolloop.Loop{
		Client: f.host.client(), Stage: spec.StageImplement, Prompt: "Write.", Workspace: f.host.opts.Cwd, Builtins: []string{}, Deadline: 20 * time.Second,
		Tools: []toolloop.Tool{{ToolSpec: llm.ToolSpec{Name: toolloop.WriteToolName, Parameters: json.RawMessage(`{"type":"object"}`)}, Deferred: true}},
		Gate: func(_ context.Context, call llm.ToolCall) error {
			gated = append(gated, call.Name+" "+call.Arguments)
			return errors.New("refused")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{toolloop.WriteToolName + ` {"path":"a"}`}; !slices.Equal(gated, want) {
		t.Fatalf("gated = %q, want %q", gated, want)
	}
	definition, err := os.ReadFile(filepath.Join(f.start.GeminiDir, "config", "agents", f.start.Agent, "agent.md"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(definition); !strings.Contains(got, mcp.LoadToolName+": {eager: true}") || !strings.Contains(got, mcp.RunToolName+": {eager: true}") || strings.Contains(got, " "+toolloop.WriteToolName+": {eager: true}") {
		t.Fatalf("the agent definition does not offer load_tool and run_tool in place of write:\n%s", got)
	}
}
