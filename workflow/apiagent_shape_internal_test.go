package workflow

import (
	"encoding/json"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

func TestBridgeCallRecognizesAPIAgentToolUpdates(t *testing.T) {
	input := json.RawMessage(`{"arguments":{},"server":"workflow","tool":"read"}`)
	calls := []acp.ToolCallUpdate{
		{
			ToolCallID: "call-1",
			Title:      "mcp_workflow_read",
			Kind:       acp.ToolKindOther,
			Status:     acp.ToolStatusInProgress,
			RawInput:   input,
		},
		{
			ToolCallID: "call-1",
			Title:      "mcp_workflow_read",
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
		if !ok || got != "read" {
			t.Fatalf("status %q: bridgeCall = %q, %v; want read, true", call.Status, got, ok)
		}
	}
}
