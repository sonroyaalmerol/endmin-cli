package workflow

import (
	"encoding/json"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
)

func TestBridgeCallRecognizesAPIAgentToolUpdates(t *testing.T) {
	input := json.RawMessage(`{"arguments":{},"server":"workflow","tool":"read_file"}`)
	calls := []acp.ToolCallUpdate{
		{
			ToolCallID: "call-1",
			Title:      "mcp_workflow_read_file",
			Kind:       acp.ToolKindOther,
			Status:     acp.ToolStatusInProgress,
			RawInput:   input,
		},
		{
			ToolCallID: "call-1",
			Title:      "mcp_workflow_read_file",
			Kind:       acp.ToolKindOther,
			Status:     acp.ToolStatusCompleted,
			RawInput:   input,
			Content: []acp.ToolCallContent{{
				Type:    "content",
				Content: &acp.ContentBlock{Type: "text", Text: "file contents"},
			}},
		},
	}
	for _, call := range calls {
		got, ok := bridgeCall(call)
		if !ok || got != llm.ReadFileToolName {
			t.Fatalf("status %q: bridgeCall = %q, %v; want read_file, true", call.Status, got, ok)
		}
	}
}
