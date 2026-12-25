package toolbridge

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

type deferringHost struct{ Host }

func (deferringHost) Describe() adapter.Description {
	return adapter.Description{Tools: []adapter.ToolSpec{{Name: "deploy_probe", Deferred: true}}}
}

type listedTools struct{ mcp.Handler }

func (listedTools) Tools() []mcp.Tool {
	schema := json.RawMessage(`{"type":"object"}`)
	return []mcp.Tool{{Name: "deploy_probe", InputSchema: schema}, {Name: "status_probe", InputSchema: schema}}
}

func TestToolSignaturesGiveLoadAndRunInPlaceOfDeferredTools(t *testing.T) {
	text := Signatures("workflow", deferring(listedTools{}, deferringHost{}).Tools()).String()
	if strings.Contains(text, "- deploy_probe(") {
		t.Fatalf("signatures list a deferred tool:\n%s", text)
	}
	for _, want := range []string{"- status_probe()", "- load_tool(name)", "- run_tool(arguments: object, name)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("signatures lack %q:\n%s", want, text)
		}
	}
}
