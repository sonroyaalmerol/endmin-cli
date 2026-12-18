package core

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestToolSignaturesNameRequiredArgumentsFirstAndTheirChoices(t *testing.T) {
	text := toolSignatures([]coding.MCPTool{{
		Name:        "git_inspect",
		InputSchema: json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["status","diff","log","show"]},"paths":{"type":"array"},"limit":{"type":"integer"},"ref":{"type":"string"}}}`),
	}, {Name: "workflow_ls", InputSchema: json.RawMessage(`{"type":"object"}`)}})
	for _, want := range []string{"- git_inspect(action: status|diff|log|show, limit?: integer, paths?: array, ref?)", "- workflow_ls()"} {
		if !strings.Contains(text, want) {
			t.Fatalf("signatures lack %q:\n%s", want, text)
		}
	}
}

func TestOnlyAgySessionsGetToolSignatures(t *testing.T) {
	f := newFixture(t, nil)
	f.host.sess.setModel("zai/glm-5")
	if got := f.host.signaturesFor(); got != "" {
		t.Fatalf("an API model got signatures: %q", got)
	}
}

func TestAStageSessionDoesNotHearTheConversationBeforeASwitch(t *testing.T) {
	f := newFixture(t, nil)
	carried := "what the ops workflow did"
	f.host.carried.Store(&carried)
	if got := f.host.carriedFor(true); got != "" {
		t.Fatalf("a stage session got %q", got)
	}
	if got := f.host.carriedFor(false); got != carried {
		t.Fatalf("the chat session got %q, want what was carried", got)
	}
}
