package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// TestAgyCallsTheHotBridgeToolsAsFunctions has the cheapest agy model read a
// file through the bridge: read_file must reach it as a function of its own,
// not through call_mcp_tool, and its arguments must pass the bridge's check.
func TestAgyCallsTheHotBridgeToolsAsFunctions(t *testing.T) {
	dir := testkit.GitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "word.txt"), []byte("MARIGOLD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := liveHost(t, dir, spec.ModelConfig{})
	model := os.Getenv("ENDMIN_E2E_AGY_MODEL")
	if model == "" {
		model = "antigravity/gemini-4-hydrogen-low"
	}
	hr, session, err := h.openSession(t.Context(), agent.SessionOptions{
		Cwd:        dir,
		McpServers: []acp.McpServer{h.bridge.server()},
	}, model)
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
			case "mcp_workflow_" + llm.ReadFileToolName:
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
