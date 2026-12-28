package harness

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

func TestAnAgentWorkersPolicyAllowsItsServerOnly(t *testing.T) {
	policy := agentWorkerPolicy("endmin-review")
	decide := func(call acp.ToolCallUpdate) agent.Verdict {
		decision, err := policy.Decide(t.Context(), agent.PermissionRequest{Request: acp.PermissionRequest{ToolCall: call}})
		if err != nil {
			t.Fatal(err)
		}
		return decision.Verdict
	}
	mcp := func(server string) acp.ToolCallUpdate {
		return acp.ToolCallUpdate{Title: "MCP Tool read_file", Name: "call_mcp_tool", RawInput: json.RawMessage(`{"ServerName":"` + server + `","ToolName":"read_file"}`)}
	}
	if decide(mcp("endmin-review")) != agent.VerdictAllow {
		t.Error("its own server is refused")
	}
	for what, call := range map[string]acp.ToolCallUpdate{
		"another server": mcp("workflow"), "a native read": {Name: "view_file", Kind: acp.ToolKindRead}, "a shell": {Name: "run_command", Kind: acp.ToolKindExecute},
	} {
		if decide(call) != agent.VerdictReject {
			t.Errorf("%s is allowed", what)
		}
	}
}

func TestAnAgentWorkersBodyLeavesOutTheSchemasAgyShowsItself(t *testing.T) {
	eager := mcp.Tool{Name: "scout_read", Description: "Read.", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`), Meta: mcp.ToolMeta{AlwaysLoad: true}}
	hidden := mcp.Tool{Name: "rare_tool", Description: "Rare.", InputSchema: json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string"}}}`)}
	if text := describeTools([]mcp.Tool{eager}).String(); text != "" {
		t.Fatalf("eager tools were described again: %q", text)
	}
	text := describeTools([]mcp.Tool{eager, hidden}).String()
	if strings.Contains(text, "scout_read") || !strings.Contains(text, "rare_tool") || !strings.Contains(text, `"mode"`) {
		t.Fatalf("tool description = %q, want only the tool agy hides", text)
	}
}

func TestAnAgentWorkerSaysWhatItThinksAndWrites(t *testing.T) {
	var got []toolloop.LoopEvent
	said := workerSaid{emit: func(event toolloop.LoopEvent) { got = append(got, event) }}
	chunk := func(kind agent.EventType, text string) {
		said.observe(agent.Event{Type: kind, Data: agent.TextChunk{Content: acp.TextBlock(text)}})
	}
	chunk(agent.EventThoughtChunk, "read the ")
	chunk(agent.EventThoughtChunk, "diff")
	chunk(agent.EventMessageChunk, "Looks ")
	said.observe(agent.Event{Type: agent.EventUsage})
	chunk(agent.EventMessageChunk, "fine.")
	said.observe(agent.Event{Type: agent.EventToolCall})
	chunk(agent.EventMessageChunk, "Done.")
	said.flush()
	want := []toolloop.LoopEvent{
		{Kind: toolloop.LoopThinking, Text: "read the diff"},
		{Kind: toolloop.LoopText, Text: "Looks fine."},
		{Kind: toolloop.LoopText, Text: "Done."},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("steps = %+v", got)
	}
}

func TestAntigravityWorkerCountsTurnAfterContextUpdates(t *testing.T) {
	collector := metrics.NewCollector()
	worker := Worker{Recorder: collector, ModelRef: metrics.SplitModelRef}
	const model = "antigravity/worker"
	for _, used := range []int64{8300, 12450, 15600} {
		update := acp.UsageUpdate{Used: used, Size: 1 << 20, Meta: &acp.UsageMeta{}}
		if worker.recordUsage(t.Context(), model, update) {
			t.Fatalf("context update with %d tokens was counted as a call", used)
		}
	}
	end := agent.TurnEnd{Usage: &acp.PromptUsage{InputTokens: 8354, CachedReadTokens: 802658, OutputTokens: 1646}}
	worker.recordTurn(t.Context(), model, end, telemetry.Turn{})
	totals := collector.Snapshot().Totals
	if totals.Calls != 1 || totals.PromptTokens != 811012 || totals.CacheReadTokens != 802658 || totals.CompletionTokens != 1646 {
		t.Fatalf("turn totals = %+v, want one call with 812658 tokens including 802658 cached", totals)
	}
}
