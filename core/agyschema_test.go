package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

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
