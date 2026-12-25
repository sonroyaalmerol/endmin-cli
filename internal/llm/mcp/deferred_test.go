package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

func TestADeferredToolWithAnUnreadableSchemaStaysHiddenAndIsRefused(t *testing.T) {
	set, err := mcp.NewDeferredSet([]mcp.DeferredTool{{Tool: mcp.Tool{Name: "probe"}}})
	if err == nil || !set.Has("probe") {
		t.Fatalf("NewDeferredSet = %v, deferred %v, want the schema reported and the tool kept deferred", err, set.Has("probe"))
	}
	_, _, refusal := set.Unwrap(json.RawMessage(`{"name":"probe","arguments":{}}`))
	if refusal == nil || !refusal.IsError || !strings.Contains(refusal.Text, "schema is not valid JSON") {
		t.Fatalf("Unwrap refusal = %+v, want a refusal that gives the schema error", refusal)
	}
}
