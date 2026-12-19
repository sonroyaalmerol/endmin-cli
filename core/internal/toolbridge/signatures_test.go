package toolbridge

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

func TestToolSignaturesNameRequiredArgumentsFirstAndTheirChoices(t *testing.T) {
	text := Signatures("workflow", []mcp.Tool{{
		Name:        "git_inspect",
		InputSchema: json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["status","diff","log","show"]},"paths":{"type":"array"},"limit":{"type":"integer"},"ref":{"type":"string"}}}`),
	}, {Name: "workflow_ls", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "read_file", InputSchema: json.RawMessage(`{"type":"object"}`), Meta: mcp.ToolMeta{AlwaysLoad: true}}}).String()
	if strings.Contains(text, "read_file") {
		t.Fatalf("signatures list a tool agy loads as a function:\n%s", text)
	}
	for _, want := range []string{"- git_inspect(action: status|diff|log|show, limit?: integer, paths?: array, ref?)", "- workflow_ls()"} {
		if !strings.Contains(text, want) {
			t.Fatalf("signatures lack %q:\n%s", want, text)
		}
	}
}
