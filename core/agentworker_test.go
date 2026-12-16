package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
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
	return f.host.runAgentLoop(t.Context(), "antigravity/gemini-x", &llm.Loop{
		Client: f.host.client(), Stage: spec.StageImplement, SystemPrompt: "Be brief.", Prompt: "Change the port.",
		Workspace: f.host.opts.Cwd, Builtins: []string{llm.ReadFileToolName}, Gate: llm.AllowAll, Deadline: 20 * time.Second,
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
			read = f.call(ctx, t, llm.ReadFileToolName, map[string]any{"path": "app.env"})
			return // ends its turn without a report
		}
		f.call(ctx, t, llm.SubmitToolName, map[string]any{"markdown": workerReport, "outcome": "done"})
	}})
	output, err := f.run(t)
	if err != nil || output.Outcome != spec.OutcomeDone || strings.TrimSpace(output.Markdown) != strings.TrimSpace(workerReport) {
		t.Fatalf("output = %+v, %v", output, err)
	}
	if strings.Contains(read, "tr0ub4dor") || !strings.Contains(read, "{{secret:db_password}}") {
		t.Fatalf("the worker read %q", read)
	}
	if prompts != 2 {
		t.Fatalf("prompted %d times, want a reminder to hand in the report", prompts)
	}
	definition, err := os.ReadFile(filepath.Join(f.start.GeminiDir, "config", "agents", f.start.Agent, "agent.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tools: []", "name: endmin-implement", "read_file: {eager: true}", `"path"`} {
		if !strings.Contains(string(definition), want) {
			t.Errorf("the agent definition lacks %q:\n%s", want, definition)
		}
	}
	if strings.Contains(string(definition), "bash") || f.start.Agent == agent.AgyAgentName {
		t.Errorf("the worker shares the main session's definition or has a tool its loop has not:\n%s", definition)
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

// With nothing but agy configured, the primary model picks the workflow.
func TestThePrimaryModelClassifiesWhenNothingElseCan(t *testing.T) {
	var f *workerFixture
	var asked string
	f = newWorkerFixture(t, testkit.Script{PromptHook: func(ctx context.Context, p acp.PromptParams) {
		asked = p.Prompt[0].Text
		f.call(ctx, t, llm.SubmitToolName, map[string]any{"markdown": `{"answers":[{"question":"workflow","answer":"ops","sure":true,"reason":"It is about a server."}]}`, "outcome": "advance"})
	}})
	f.host.opts.Models.Roles = nil
	f.host.sess.setModel("antigravity/gemini-x")
	pick, reason := f.host.route(t.Context(), "restart nginx on web-1")
	if pick != "ops" || reason != "It is about a server." {
		t.Fatalf("picked %q because %q; the model was asked:\n%s", pick, reason, asked)
	}
	f.host.opts.HasUI = true
	if later := "now have a look at the disk usage on web-1 as well please"; !f.host.canRoute(later) || f.host.shouldRoute(later) {
		t.Fatal("a later prompt waits for a slow classifier")
	}
	if !strings.Contains(asked, "restart nginx") || !strings.Contains(asked, "workflow: Which workflow type") {
		t.Fatalf("asked:\n%s", asked)
	}
}
