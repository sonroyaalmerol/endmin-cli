package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// TestAgyCallsTheHotBridgeToolsAsFunctions has the cheapest agy model read a
// file through the bridge: read_file must reach it as a function of its own,
// not through call_mcp_tool, and its arguments must pass the bridge's check.
func TestAgyCallsTheHotBridgeToolsAsFunctions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stage  int
		prefix string
	}{
		{"home", -1, "mcp_workflow_"},
		{"execute", workflow.StageExecute, "mcp_workflow_execute_"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkDirectRead(t, tc.stage, tc.prefix) })
	}
}

func checkDirectRead(t *testing.T, stage int, prefix string) {
	dir := testkit.GitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "word.txt"), []byte("MARIGOLD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := liveHost(t, dir, spec.ModelConfig{})
	model := e2eAgyModel()
	hr, session, err := h.openSession(t.Context(), agent.SessionOptions{
		Cwd:        dir,
		McpServers: []acp.McpServer{h.bridge.StageServer(stage)},
	}, model, stage)
	if err != nil {
		t.Fatal(err)
	}
	sub := hr.runtime().Subscribe()
	if _, err := session.Prompt(t.Context(), []acp.ContentBlock{acp.TextBlock("Read word.txt with read_file, then reply with only the word it holds.")}); err != nil {
		t.Fatal(err)
	}
	sub.Unsubscribe()
	var reply strings.Builder
	var direct, indirect, failed bool
	for event := range sub.Events() {
		switch data := event.Data.(type) {
		case agent.TextChunk:
			if event.Type == agent.EventMessageChunk {
				reply.WriteString(data.Content.Text)
			}
		case acp.ToolCallUpdate:
			t.Logf("%s %s %s %s %.300s", event.Type, data.Name, data.Title, data.Status, data.RawOutput)
			switch data.Name {
			case prefix + toolloop.ReadFileToolName:
				direct = true
			case "call_mcp_tool":
				indirect = true
			}
			if data.Status == "failed" || strings.Contains(string(data.RawOutput), "not valid") {
				failed = true
			}
		}
	}
	if n := sub.Dropped(); n > 0 {
		t.Logf("%d events were dropped", n)
	}
	t.Logf("reply: %s", reply.String())
	if !direct || indirect {
		t.Fatalf("read_file called directly = %v, through call_mcp_tool = %v", direct, indirect)
	}
	if failed {
		t.Fatal("a bridge call failed")
	}
	if !strings.Contains(reply.String(), "MARIGOLD") {
		t.Fatalf("reply %q lacks the word", reply.String())
	}
}

// TestAgyWorkerCallsItsToolsAsFunctions has the cheapest agy model run a
// worker that reads a file: its directly called tools must pass the worker's
// policy and its native-tool watch.
func TestAgyWorkerCallsItsToolsAsFunctions(t *testing.T) {
	dir := testkit.GitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "word.txt"), []byte("MARIGOLD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := liveHost(t, dir, spec.ModelConfig{})
	out, err := h.runAgentLoop(t.Context(), e2eAgyModel(), &toolloop.Loop{
		Client:       h.client(),
		Stage:        spec.StageImplement,
		SystemPrompt: prompt.Content("You implement small changes."),
		Prompt:       "Change nothing. Read word.txt with read_file and report the word it holds under '## Changes', and 'none' under '## Checks'.",
		Workspace:    dir,
		Builtins:     []string{toolloop.ReadFileToolName},
		Gate:         toolloop.AllowAll,
		Deadline:     3 * time.Minute,
	})
	t.Logf("%v\n%s", err, out.Markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Markdown, "MARIGOLD") {
		t.Fatalf("report lacks the word:\n%s", out.Markdown)
	}
}

func e2eAgyModel() string {
	if model := os.Getenv("ENDMIN_E2E_AGY_MODEL"); model != "" {
		return model
	}
	return "antigravity/gemini-4-hydrogen-low"
}
