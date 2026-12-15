package apiagent_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/apiagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

func TestSessionIDsAreUniqueAcrossAgents(t *testing.T) {
	handler := &fakeMCP{tools: testTools(), hook: func(context.Context, string, json.RawMessage) (llm.MCPResult, error) {
		return llm.MCPResult{Text: "ok"}, nil
	}}
	first := newRuntime(t, apiagent.Options{Client: &fakeCompleter{}}, handler)
	second := newRuntime(t, apiagent.Options{Client: &fakeCompleter{}}, handler)
	firstSession, err := first.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	secondSession, err := second.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if firstSession.ID() == secondSession.ID() {
		t.Fatalf("two agents issued the same session id %q", firstSession.ID())
	}
	next, err := first.NewSession(t.Context(), agent.SessionOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if next.ID() == firstSession.ID() {
		t.Fatalf("one agent reused session id %q", firstSession.ID())
	}
	for _, id := range []string{firstSession.ID(), secondSession.ID(), next.ID()} {
		if !strings.HasPrefix(id, "api-") {
			t.Fatalf("session id %q lost its prefix", id)
		}
	}
}
