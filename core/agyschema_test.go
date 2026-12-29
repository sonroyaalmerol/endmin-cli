package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func TestPolicyAllowsReadsOfAgyToolSchemasWithoutAsking(t *testing.T) {
	answers := &approver{}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.Events = answers.sink
	})
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	schema := filepath.Join(agent.AgyToolSchemaDir(f.host.opts.AgentDir), "workflow", "project_check.json")
	if err := f.host.workspaces.Allowed(t.Context(), schema, guard.ReadAccess); err != nil {
		t.Fatalf("Allowed(read, %s) = %v, want nil: agy reads its own tool schemas", schema, err)
	}
	answers.mu.Lock()
	asked := len(answers.titles)
	answers.mu.Unlock()
	if asked != 0 {
		t.Fatalf("a read of an agy tool schema asked the user %d times, want 0", asked)
	}
}

func TestPolicyRefusesWritesOfAgyToolSchemas(t *testing.T) {
	f := newFixture(t, nil)
	schema := filepath.Join(agent.AgyToolSchemaDir(f.host.opts.AgentDir), "workflow", "project_check.json")
	if err := f.host.workspaces.Allowed(t.Context(), schema, guard.WriteAccess); err == nil {
		t.Fatalf("Allowed(write, %s) = nil, want a refusal: agy tool schemas are read-only", schema)
	}
}

func TestPolicyAllowsBareReadsOfAgyOwnFilesWithoutAsking(t *testing.T) {
	answers := &approver{}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.Events = answers.sink
	})
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	f.host.setEntries(stageEntries(workflow.StageResearch))
	schema := filepath.Join(agent.AgyToolSchemaDir(f.host.opts.AgentDir), "workflow", "project_check.json")
	step := filepath.Join(agent.AgyStepDir(f.host.opts.AgentDir, f.host.SessionID()), "steps", "5", "output.txt")
	for _, path := range []string{schema, step} {
		decision := decideBare(t, f.host, acp.ToolCallUpdate{
			ToolCallID: "call-agy-own",
			Name:       toolloop.ReadFileToolName,
			RawInput:   []byte(`{"path":` + quote(path) + `,"offset":1,"limit":5}`),
		})
		if decision.Verdict != agent.VerdictAllow {
			t.Errorf("bare read_file of %s = %v (%s), want allow: agy reads its own files", path, decision.Verdict, decision.Reason)
		}
	}
	answers.mu.Lock()
	asked := len(answers.titles)
	answers.mu.Unlock()
	if asked != 0 {
		t.Fatalf("bare reads of agy's own files asked the user %d times, want 0", asked)
	}
}

func TestAgyToolSchemasAreReadableButNotWritable(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	dir := filepath.Join(agent.AgyToolSchemaDir(host.opts.AgentDir), "workflow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	schema := filepath.Join(dir, "project_check.json")
	const body = `{"name":"project_check","parameters":{"required":["kind"]}}`
	if err := os.WriteFile(schema, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// Execute is the stage that edits, so it is where a write must still fail.
	host.setEntries(stageEntries(workflow.StageExecute))
	host.SetActive([]string{toolloop.ReadToolName, toolloop.EditToolName})

	result, err := callBridgeTool(t, host, toolloop.ReadFileToolName, map[string]any{"path": schema})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, `"required":["kind"]`) {
		t.Fatalf("read_file on an agy tool schema = %q (error %v), want the schema so the model need not guess arguments", result.Text, result.IsError)
	}
	result, err = callBridgeTool(t, host, toolloop.EditFileToolName, map[string]any{"path": schema, "old": "kind", "new": "action"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("edit_file on an agy tool schema succeeded: %q, want it refused", result.Text)
	}
	data, err := os.ReadFile(schema)
	if err != nil || string(data) != body {
		t.Fatalf("schema after the refused edit = %q, %v; want it unchanged", data, err)
	}
	// Other files under the agent directory stay unreadable.
	other := filepath.Join(host.opts.AgentDir, "settings.db")
	if err := os.WriteFile(other, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err = callBridgeTool(t, host, toolloop.ReadFileToolName, map[string]any{"path": other})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || strings.Contains(result.Text, "secret") {
		t.Fatalf("read_file on another agent-dir file = %q (error %v), want it refused", result.Text, result.IsError)
	}
}

// agy puts long tool output in a file of its session and has the model read
// it; the read must work, and only for the session's own files.
func TestAgyStepOutputOfTheSessionIsReadable(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	write := func(session, text string) string {
		t.Helper()
		path := filepath.Join(agent.AgyStepDir(host.opts.AgentDir, session), "steps", "5", "output.txt")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	own := write(host.SessionID(), "drwxr-xr-x k8s-apps")
	other := write("another-session", "not yours")
	host.SetActive([]string{toolloop.ReadToolName})
	result, err := callBridgeTool(t, host, toolloop.ReadFileToolName, map[string]any{"path": own})
	if err != nil || result.IsError || !strings.Contains(result.Text, "k8s-apps") {
		t.Fatalf("read_file on the session's step output = %q, %v", result.Text, err)
	}
	result, err = callBridgeTool(t, host, toolloop.ReadFileToolName, map[string]any{"path": other})
	if err != nil || !result.IsError {
		t.Fatalf("read_file on another session's step output = %q, %v; want it refused", result.Text, err)
	}
}

// A result that was cut names the file with the whole of it, so that file
// must open although it lies in the agent directory.
func TestATextSavedWholeIsReadable(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	before := spill.Dir(filepath.Join(host.opts.AgentDir, "tmp", "spill"))
	spill.Use(before)
	t.Cleanup(func() { spill.Use(spill.Dir(t.TempDir())) })
	path, err := spill.Keep("line one\nthe verdict\n")
	if err != nil {
		t.Fatal(err)
	}
	host.setEntries(stageEntries(workflow.StageExecute))
	host.SetActive([]string{toolloop.ReadToolName, toolloop.EditToolName, toolloop.GrepSearchToolName})
	for tool, args := range map[string]map[string]any{
		toolloop.ReadFileToolName:   {"path": path},
		toolloop.GrepSearchToolName: {"path": path, "pattern": "verdict"},
	} {
		result, err := callBridgeTool(t, host, tool, args)
		if err != nil || result.IsError || !strings.Contains(result.Text, "the verdict") {
			t.Errorf("%s = %q (error %v), %v", tool, result.Text, result.IsError, err)
		}
	}
	result, err := callBridgeTool(t, host, toolloop.EditFileToolName, map[string]any{"path": path, "old": "one", "new": "two"})
	if err != nil || !result.IsError {
		t.Fatalf("an edit of it = %+v, %v, want it refused", result, err)
	}
}

// Gemini refuses a whole request for one schema with an empty choice.
func TestNoToolOffersAnEmptyChoice(t *testing.T) {
	f := newFixture(t, nil)
	for _, tool := range newBridgeHandler(f.host).Tools() {
		if testkit.EmptyChoice(t, tool.InputSchema) {
			t.Errorf("%s has an empty value in an enum", tool.Name)
		}
	}
}
