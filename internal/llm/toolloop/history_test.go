package toolloop

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestWorkerUsesProviderRetentionUnlessOverridden(t *testing.T) {
	for _, mode := range []string{"long", "none", "short"} {
		l := Loop{Model: spec.ModelRef{Provider: "test", ID: "model"}, Client: &llm.Client{Providers: map[string]spec.Provider{"test": {CacheRetention: mode}}}}
		if l.cacheRetention() != mode {
			t.Errorf("retention = %q, want %q", l.cacheRetention(), mode)
		}
		l.CacheRetention = "short"
		if l.cacheRetention() != "short" {
			t.Fatal("ignored explicit override")
		}
	}
}

func TestWorkerProgramsProtectAgentSettings(t *testing.T) {
	l := Loop{Workspace: t.TempDir(), AgentDir: t.TempDir(), Client: &llm.Client{}, Stage: spec.StageImplement}
	_, tools, _, err := l.prepare()
	if err != nil {
		t.Fatal(err)
	}
	defer l.background.Close()
	args, err := json.Marshal(programArgs{Argv: []string{"strings", filepath.Join(l.AgentDir, "settings.db")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tools[RunProgramToolName].Run(t.Context(), args); err == nil || !strings.Contains(err.Error(), "settings database") {
		t.Fatalf("guard = %v", err)
	}
}

func TestClipLargeBatchAndOldImages(t *testing.T) {
	images := []llm.Image{{Data: []byte("image")}}
	h := []llm.Message{{Role: "user", Images: images}, {Role: "assistant"}, {Role: "tool", Images: images}, {Role: "assistant"}, {Role: "tool", Images: images}}
	out := clipOldToolOutput(h, recentTurnStart(h, 1), 1)
	if len(out[0].Images) != 1 || len(out[2].Images) != 0 || len(out[4].Images) != 1 || messageBytes(out) >= messageBytes(h) {
		t.Fatal("expected only the old tool image to be removed")
	}
	batch := make([]llm.Message, 5)
	for i := range batch {
		batch[i] = llm.Message{Role: "tool", Content: strings.Repeat("x", 4000)}
	}
	if size := messageBytes(clipOversizedMessages(batch, 8000)); size > 8000 || len(batch[0].Content) != 4000 {
		t.Fatalf("clipped batch = %d bytes", size)
	}
}

func historyTurns(oldTurns, recentTurns, oldBytes, recentBytes int) []llm.Message {
	messages := []llm.Message{{Role: "system", Content: "You are a worker."}, {Role: "user", Content: "Do the stage."}}
	total := oldTurns + recentTurns
	for i := range total {
		size := oldBytes
		if i >= oldTurns {
			size = recentBytes
		}
		id := fmt.Sprintf("call_%d", i)
		messages = append(messages,
			llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: id, Name: ReadFileToolName, Arguments: `{"path":"a.txt"}`}}},
			llm.Message{Role: "tool", ToolCallID: id, Content: strings.Repeat("x", size)},
		)
	}
	return messages
}

func TestCompactHistoryDropsOldTurnsAboveTheTarget(t *testing.T) {
	const budget = 64 << 10
	messages := historyTurns(4, 4, 8<<10, 14<<10)
	if messageBytes(messages) <= budget {
		t.Fatalf("setup: history = %d bytes, want over the %d byte budget", messageBytes(messages), budget)
	}
	compacted := compactHistory(messages, budget)
	if len(compacted) >= len(messages) {
		t.Fatalf("messages after compaction = %d, want fewer than %d once old output clipping stays above the %d byte target", len(compacted), len(messages), compactTarget(budget))
	}
	if size := messageBytes(compacted); size > compactTarget(budget) {
		t.Fatalf("compacted history = %d bytes, want at most the %d byte target", size, compactTarget(budget))
	}
}

func TestCompactHistoryStopsAfterClippingOldOutputUnderTheTarget(t *testing.T) {
	const budget = 64 << 10
	messages := historyTurns(8, 4, 8<<10, 1<<10)
	compacted := compactHistory(messages, budget)
	if len(compacted) != len(messages) {
		t.Fatalf("messages after compaction = %d, want all %d kept once clipping old output reaches the %d byte target", len(compacted), len(messages), compactTarget(budget))
	}
	if !strings.Contains(compacted[3].Content, "read_file a.txt") {
		t.Fatalf("old tool output lost its source: %q", compacted[3].Content)
	}
	for i := 9; i < len(compacted); i += 2 {
		if compacted[i].Content != messages[i].Content {
			t.Fatalf("tool result %d discarded after the first three clips reached the target", i)
		}
	}
	if size := messageBytes(compacted); size > compactTarget(budget) {
		t.Fatalf("compacted history = %d bytes, want at most the %d byte target", size, compactTarget(budget))
	}
}

func TestCompactHistoryLeavesHeadroomForFollowingTurns(t *testing.T) {
	const budget = 64 << 10
	target := compactTarget(budget)
	messages := historyTurns(6, 4, 8<<10, 14<<10)
	compacted := compactHistory(messages, budget)
	if size := messageBytes(compacted); size > target {
		t.Fatalf("compacted history = %d bytes, want at most the %d byte target", size, target)
	}
	next := slices.Clone(compacted)
	for i := range 2 {
		id := fmt.Sprintf("after_%d", i)
		next = append(next,
			llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: id, Name: ReadFileToolName, Arguments: `{"path":"a.txt"}`}}},
			llm.Message{Role: "tool", ToolCallID: id, Content: strings.Repeat("y", (budget-target)/3)},
		)
	}
	if messageBytes(next) > budget {
		t.Fatalf("setup: history after two turns = %d bytes, want at most the %d byte budget", messageBytes(next), budget)
	}
	again := compactHistory(next, budget)
	if len(again) != len(next) || messageBytes(again) != messageBytes(next) {
		t.Fatalf("second compaction changed %d messages into %d, want the %d messages and %d bytes untouched while under the %d byte budget", len(next), len(again), len(next), messageBytes(next), budget)
	}
}

var compactHistorySink []llm.Message

func BenchmarkCompactHistory(b *testing.B) {
	messages := historyTurns(16, 4, 8<<10, 14<<10)
	budget := 64 << 10
	b.ReportAllocs()
	b.SetBytes(int64(messageBytes(messages)))
	for b.Loop() {
		compactHistorySink = compactHistory(messages, budget)
	}
}

func TestClipParallelResultsByCallIDUntilTarget(t *testing.T) {
	messages := []llm.Message{
		{Role: "assistant", ToolCalls: []llm.ToolCall{
			{ID: "first", Name: ReadFileToolName, Arguments: `{"path":"one.go"}`},
			{ID: "second", Name: ReadFileToolName, Arguments: `{"path":"two.go"}`},
		}},
		{Role: "tool", ToolCallID: "second", Content: strings.Repeat("a", 1024)},
		{Role: "tool", ToolCallID: "first", Content: strings.Repeat("b", 1024)},
	}
	out := clipOldToolOutput(messages, len(messages), messageBytes(messages)-512)
	if !strings.Contains(out[1].Content, "read_file two.go") || len(out[2].Content) != 1024 || len(messages[1].Content) != 1024 {
		t.Fatalf("unexpected compaction: %v", out)
	}
}
