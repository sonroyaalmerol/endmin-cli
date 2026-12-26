package inprocess

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

func compactionTools() []llm.ToolSpec {
	return []llm.ToolSpec{{
		Name:        "read",
		Description: prompt.Content("Read a file"),
		Parameters:  json.RawMessage(`{"type":"object"}`),
	}}
}

// compactionSize inverts compactHistory's target derivation: target is
// size/2-toolSchemaBytes(tools)/4, so a caller that wants a given target has to
// ask for twice the target plus the framing.
func compactionSize(target int64, tools []llm.ToolSpec) int64 {
	return 2 * (target + toolSchemaBytes(tools)/4)
}

// compactionRun is a history long enough for pass 1 to reach back past the
// verbatim window: five assistant turns put the window start on the second
// assistant, so the tool output that answers the first turn is compactable.
func compactionRun(toolOutput string) []llm.Message {
	return []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "call_1", Name: "read", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "call_1", Content: toolOutput},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "u1"},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "u2"},
		{Role: "assistant", Content: "a3"},
		{Role: "user", Content: "u3"},
		{Role: "assistant", Content: "a4"},
	}
}

func TestRecordPromptTokensKeepsReportedCountsAndEstimatesTheRest(t *testing.T) {
	s := &session{history: []llm.Message{{Role: "user", Content: "hello"}}}
	estimated := estimatePromptTokens(s.history)
	if estimated == 42 || estimated == 0 {
		t.Fatalf("estimatePromptTokens = %d, want a value distinct from the reported 42", estimated)
	}
	s.recordPromptTokens(42)
	if got := s.promptTokens(); got != 42 {
		t.Fatalf("promptTokens = %d, want the reported 42", got)
	}
	// A provider that omits the count still moves the watermark, because a zero
	// would disable compaction for the whole session.
	s.recordPromptTokens(0)
	if got := s.promptTokens(); got != estimated {
		t.Fatalf("promptTokens after zero = %d, want the estimate %d", got, estimated)
	}
	s.recordPromptTokens(-7)
	if got := s.promptTokens(); got != estimated {
		t.Fatalf("promptTokens after a negative count = %d, want the estimate %d", got, estimated)
	}
}

func TestSameMessageComparesEveryReplayableField(t *testing.T) {
	base := llm.Message{
		Role:       "assistant",
		Content:    "hi",
		ToolCalls:  []llm.ToolCall{{ID: "call_1", Name: "read", Arguments: "{}"}},
		ToolCallID: "call_0",
		Name:       "read",
	}
	if !sameMessage(base, llm.Message{
		Role:       "assistant",
		Content:    "hi",
		ToolCalls:  []llm.ToolCall{{ID: "call_1", Name: "read", Arguments: "{}"}},
		ToolCallID: "call_0",
		Name:       "read",
	}) {
		t.Fatal("identical messages must compare equal")
	}
	cases := []struct {
		name   string
		mutate func(message *llm.Message)
	}{
		{"role", func(m *llm.Message) { m.Role = "user" }},
		{"content", func(m *llm.Message) { m.Content = "bye" }},
		{"tool_call_id", func(m *llm.Message) { m.ToolCallID = "call_9" }},
		{"name", func(m *llm.Message) { m.Name = "write" }},
		{"tool calls", func(m *llm.Message) { m.ToolCalls[0].Arguments = `{"path":"b.go"}` }},
		{"tool call count", func(m *llm.Message) { m.ToolCalls = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			other := base
			other.ToolCalls = slices.Clone(base.ToolCalls)
			tc.mutate(&other)
			if sameMessage(base, other) {
				t.Fatalf("sameMessage accepted a message with a different %s", tc.name)
			}
		})
	}
}

func TestCompactToolOutputReplacesOnlyOldLongToolOutput(t *testing.T) {
	long := strings.Repeat("z", compactMinToolBytes+1)
	history := []llm.Message{
		{Role: "tool", ToolCallID: "call_1", Content: long},
		{Role: "tool", ToolCallID: "call_2", Content: strings.Repeat("z", compactMinToolBytes)},
		{Role: "assistant", Content: "a"},
		{Role: "tool", ToolCallID: "call_3", Content: compactedToolPlaceholder},
		{Role: "tool", ToolCallID: "call_4", Content: long},
	}
	original := slices.Clone(history)
	out := compactToolOutput(history, 4)
	if out[0].Content != compactedToolPlaceholder {
		t.Fatalf("old tool output = %q, want the placeholder", out[0].Content)
	}
	if out[1].Content != history[1].Content {
		t.Fatal("output at the byte floor must be left alone")
	}
	if out[2].Content != "a" {
		t.Fatalf("a non-tool message was rewritten: %+v", out[2])
	}
	if out[3].Content != compactedToolPlaceholder {
		t.Fatal("an already compacted message was rewritten")
	}
	if out[4].Content != long {
		t.Fatal("tool output inside the recent window was compacted")
	}
	if !slices.EqualFunc(history, original, sameMessage) {
		t.Fatalf("the caller's history was mutated: %+v", history)
	}
	if &out[0] == &history[0] {
		t.Fatal("compactToolOutput must return a clone")
	}
}

func TestCallIDsIgnoresEmptyIDs(t *testing.T) {
	if got := callIDs(llm.Message{Role: "user", Content: "go"}); got != nil {
		t.Fatalf("callIDs = %v, want nil for a message without tool calls", got)
	}
	got := callIDs(llm.Message{ToolCalls: []llm.ToolCall{{ID: "call_1"}, {ID: ""}, {ID: "call_2"}}})
	want := map[string]bool{"call_1": true, "call_2": true}
	if !maps.Equal(got, want) {
		t.Fatalf("callIDs = %v, want %v", got, want)
	}
}

func TestClipBlobClipsContentAndClonesToolCalls(t *testing.T) {
	content := strings.Repeat("c", 2000)
	arguments := strings.Repeat("j", 2000)
	calls := []llm.ToolCall{{ID: "call_1", Arguments: arguments}}
	history := []llm.Message{
		{Role: "user", Content: content},
		{Role: "assistant", ToolCalls: calls},
	}
	out := clipBlob(history, 0, -1, 1000)
	if want := 2000 - 1000; len(out[0].Content) > want || !strings.Contains(out[0].Content, savedNote) {
		t.Fatalf("clipped content = %d bytes, want %d ending in the note", len(out[0].Content), want)
	}
	if history[0].Content != content {
		t.Fatal("clipBlob mutated the caller's message content")
	}
	if &out[0] == &history[0] {
		t.Fatal("clipBlob must return a clone")
	}
	out = clipBlob(history, 1, 0, 1000)
	if want := 2000 - 1000; len(out[1].ToolCalls[0].Arguments) > want {
		t.Fatalf("clipped arguments = %d bytes, want %d", len(out[1].ToolCalls[0].Arguments), want)
	}
	if calls[0].Arguments != arguments {
		t.Fatal("clipBlob mutated the caller's tool calls")
	}
	if &out[1].ToolCalls[0] == &history[1].ToolCalls[0] {
		t.Fatal("clipBlob must clone the tool-call slice before writing to it")
	}
}

func TestClipOversizedTurnsClipsContent(t *testing.T) {
	content := strings.Repeat("c", 4000)
	history := []llm.Message{{Role: "user", Content: content}}
	out := clipOversizedTurns(history, 500)
	if estimatePromptTokens(out) > 500 {
		t.Fatalf("clipOversizedTurns left %d tokens, want at most 500", estimatePromptTokens(out))
	}
	if len(out[0].Content) >= len(content) || !strings.Contains(out[0].Content, savedNote) {
		t.Fatalf("content = %d bytes, want a clipped blob", len(out[0].Content))
	}
	if history[0].Content != content {
		t.Fatal("clipOversizedTurns mutated the caller's history")
	}
}

func TestClipOversizedTurnsClipsToolArguments(t *testing.T) {
	arguments := strings.Repeat("j", 4000)
	history := []llm.Message{{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "call_1", Name: "read", Arguments: arguments}}}}
	out := clipOversizedTurns(history, 500)
	if estimatePromptTokens(out) > 500 {
		t.Fatalf("clipOversizedTurns left %d tokens, want at most 500", estimatePromptTokens(out))
	}
	if len(out[0].ToolCalls[0].Arguments) >= len(arguments) {
		t.Fatalf("arguments = %d bytes, want a clipped blob", len(out[0].ToolCalls[0].Arguments))
	}
	if history[0].ToolCalls[0].Arguments != arguments {
		t.Fatal("clipOversizedTurns mutated the caller's tool calls")
	}
}

func TestClipOversizedTurnsReturnsEarly(t *testing.T) {
	history := []llm.Message{{Role: "user", Content: strings.Repeat("c", 4000)}}
	if out := clipOversizedTurns(history, 1<<20); &out[0] != &history[0] {
		t.Fatal("a history within budget must be returned unchanged")
	}
	// No replayable blob to clip.
	empty := []llm.Message{{Role: "user"}, {Role: "assistant"}}
	if index, _, _ := largestBlob(empty); index >= 0 {
		t.Fatalf("largestBlob = %d, want no blob", index)
	}
	if out := clipOversizedTurns(empty, 0); &out[0] != &empty[0] {
		t.Fatal("a history without a blob must be returned unchanged")
	}
	// The only blob is smaller than the excess, so clipping it would not bring
	// the prompt under budget.
	small := []llm.Message{{Role: "user", Content: "small"}}
	if out := clipOversizedTurns(small, 0); &out[0] != &small[0] {
		t.Fatal("a blob smaller than the excess must be left alone")
	}
}

func TestCompactHistoryDropsOldTurnsAfterCompacting(t *testing.T) {
	tools := compactionTools()
	history := compactionRun(strings.Repeat("x", 400))
	s := &session{history: history, toolList: tools}
	target := int64(60)
	out := s.compactHistory(context.Background(), compactionSize(target, tools), "watermark")
	if len(out) >= len(history) {
		t.Fatalf("compactHistory left %d messages, want pass 2 to drop the oldest turns", len(out))
	}
	if out[0].Role != "system" {
		t.Fatalf("first message = %+v, want the system prompt", out[0])
	}
	if last := out[len(out)-1]; !sameMessage(last, history[len(history)-1]) {
		t.Fatalf("last message = %+v, want the newest turn kept", last)
	}
	if got := estimatePromptTokens(out); got > target {
		t.Fatalf("compactHistory left %d tokens, want at most %d", got, target)
	}
	if s.compactionGen != 1 {
		t.Fatalf("compactionGen = %d, want 1", s.compactionGen)
	}
}

func TestCompactHistoryClipsALoneOversizedTurn(t *testing.T) {
	tools := compactionTools()
	content := strings.Repeat("c", 12000)
	history := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "task"},
		{Role: "assistant", Content: "hello"},
		{Role: "user", Content: "more"},
		{Role: "assistant", Content: content},
	}
	s := &session{history: history, toolList: tools}
	target := int64(300)
	out := s.compactHistory(context.Background(), compactionSize(target, tools), "watermark")
	if len(out) != 2 || out[0].Role != "system" {
		t.Fatalf("compactHistory = %+v, want the system prompt and the final turn", out)
	}
	if last := out[1]; len(last.Content) >= len(content) || !strings.Contains(last.Content, savedNote) {
		t.Fatalf("final content = %d bytes, want pass 3 to clip it", len(last.Content))
	}
	if got := estimatePromptTokens(out); got > target {
		t.Fatalf("compactHistory left %d tokens, want at most %d", got, target)
	}
	if s.compactionGen != 1 {
		t.Fatalf("compactionGen = %d, want 1", s.compactionGen)
	}
}

func TestDialEnvFallsBackToProcessEnvironment(t *testing.T) {
	got := dialEnv(nil, []acp.EnvVar{{Name: "EXTRA", Value: "1"}})
	want := append(os.Environ(), "EXTRA=1")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %v, want %v", got, want)
	}
}

// savedNote is in every cut that saved the whole text.
const savedNote = "is saved at"

func TestCompactDropsOnlyOldToolImages(t *testing.T) {
	images := []llm.Image{{Data: []byte("image")}}
	history := []llm.Message{{Role: "user", Images: images}, {Role: "tool", Images: images}, {Role: "tool", Images: images}}
	out := compactToolOutput(history, 2)
	if len(out[0].Images) != 1 || len(out[1].Images) != 0 || len(out[2].Images) != 1 || len(history[1].Images) != 1 || sameMessage(history[1], llm.Message{Role: "tool"}) || estimatePromptBytes(out) >= estimatePromptBytes(history) {
		t.Fatal("stale tool image must be removed and counted without changing the original or recent images")
	}
}

func TestClipOversizedBatch(t *testing.T) {
	history := make([]llm.Message, 5)
	for i := range history {
		history[i] = llm.Message{Role: "tool", Content: strings.Repeat("x", 4000)}
	}
	out := clipOversizedTurns(history, 2000)
	if estimatePromptTokens(out) > 2000 || len(history[0].Content) != 4000 {
		t.Fatal("failed to compact several oversized results independently")
	}
}

func denseTurnHistory(blob string) []llm.Message {
	history := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "task"},
	}
	for range 3 {
		history = append(history,
			llm.Message{Role: "assistant", Content: blob},
			llm.Message{Role: "user", Content: blob},
		)
	}
	return append(history, llm.Message{Role: "assistant", Content: "done"})
}

func denseToolHistory(content string) []llm.Message {
	calls := make([]llm.ToolCall, 4)
	history := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "task"},
	}
	for i := range calls {
		calls[i] = llm.ToolCall{ID: fmt.Sprintf("call_%d", i), Name: "read", Arguments: `{"path":"a.go"}`}
	}
	history = append(history, llm.Message{Role: "assistant", ToolCalls: calls})
	for _, call := range calls {
		history = append(history, llm.Message{Role: "tool", ToolCallID: call.ID, Content: content})
	}
	return append(history,
		llm.Message{Role: "assistant", Content: "a1"},
		llm.Message{Role: "user", Content: "u1"},
		llm.Message{Role: "assistant", Content: "a2"},
		llm.Message{Role: "user", Content: "u2"},
		llm.Message{Role: "assistant", Content: "a3"},
		llm.Message{Role: "user", Content: "u3"},
		llm.Message{Role: "assistant", Content: "a4"},
	)
}

func TestCompactHistoryCalibratesAgainstObservedPromptTokens(t *testing.T) {
	const size = int64(128000)
	const observed = int64(103445)
	tools := compactionTools()
	history := denseTurnHistory(strings.Repeat("x", 38600))
	s := &session{history: history, toolList: tools}
	raw := estimatePromptTokens(history) + toolSchemaBytes(tools)/bytesPerToken
	if raw >= size/2 || observed <= size*80/100 {
		t.Fatalf("precondition: raw estimate %d and observed %d do not describe a dense prompt over the watermark", raw, observed)
	}
	s.recordPromptTokens(observed)
	out := s.compactHistory(context.Background(), size, "watermark")
	if len(out) >= len(history) {
		t.Fatalf("compactHistory left %d messages, want the calibrated target to drop old turns from %d", len(out), len(history))
	}
	if got := s.promptTokens(); got > size/2 {
		t.Fatalf("promptTokens after compaction = %d, want at most %d", got, size/2)
	}
	if got := s.promptTokens(); got*100 >= size*80 {
		t.Fatalf("promptTokens after compaction = %d, want below the 80%% watermark", got)
	}
	after := estimatePromptTokens(s.history) + toolSchemaBytes(tools)/bytesPerToken
	if got, want := s.promptTokens(), after*observed/raw; got != want {
		t.Fatalf("promptTokens after compaction = %d, want the calibrated estimate %d", got, want)
	}
}

func TestCompactHistoryLeavesUncalibratedHistoryWithinBudget(t *testing.T) {
	const size = int64(128000)
	tools := compactionTools()
	history := denseTurnHistory(strings.Repeat("x", 38600))
	s := &session{history: history, toolList: tools}
	raw := estimatePromptTokens(history) + toolSchemaBytes(tools)/bytesPerToken
	if raw >= size/2-toolSchemaBytes(tools)/bytesPerToken {
		t.Fatalf("precondition: raw estimate %d exceeds the uncalibrated target", raw)
	}
	out := s.compactHistory(context.Background(), size, "watermark")
	if len(out) != len(history) {
		t.Fatalf("compactHistory left %d messages, want the uncalibrated history unchanged at %d", len(out), len(history))
	}
	if got := s.promptTokens(); got != raw {
		t.Fatalf("promptTokens = %d, want the raw estimate %d", got, raw)
	}
}

func TestCompactHistoryIgnoresObservationBelowEstimate(t *testing.T) {
	const size = int64(128000)
	tools := compactionTools()
	history := denseTurnHistory(strings.Repeat("x", 38600))
	s := &session{history: history, toolList: tools}
	raw := estimatePromptTokens(history) + toolSchemaBytes(tools)/bytesPerToken
	s.recordPromptTokens(raw / 2)
	out := s.compactHistory(context.Background(), size, "watermark")
	if len(out) != len(history) {
		t.Fatalf("compactHistory left %d messages, want an observation below the estimate to keep the history at %d", len(out), len(history))
	}
	if got := s.promptTokens(); got != raw {
		t.Fatalf("promptTokens = %d, want the unclamped raw estimate %d", got, raw)
	}
}

func TestMaskColdLockedCalibratesAgainstObservedPromptTokens(t *testing.T) {
	const size = int64(128000)
	history := denseToolHistory(strings.Repeat("x", 40000))
	s := &session{history: history}
	raw := estimatePromptTokens(history) + toolSchemaBytes(s.toolList)/bytesPerToken
	observed := raw * 2
	if raw >= coldTarget(size) || observed <= coldTarget(size) {
		t.Fatalf("precondition: raw estimate %d and observed %d do not straddle the cold target %d", raw, observed, coldTarget(size))
	}
	s.recordPromptTokens(observed)
	result := s.maskColdLocked(size)
	if result.saved <= 0 {
		t.Fatal("maskColdLocked did not mask the dense history")
	}
	if got := s.promptTokens(); got > coldTarget(size) {
		t.Fatalf("promptTokens after masking = %d, want at most %d", got, coldTarget(size))
	}
	after := estimatePromptTokens(s.history) + toolSchemaBytes(s.toolList)/bytesPerToken
	if got, want := s.promptTokens(), after*observed/raw; got != want {
		t.Fatalf("promptTokens after masking = %d, want the calibrated estimate %d", got, want)
	}
}

func TestMaskColdLockedLeavesUncalibratedHistoryUnderBudget(t *testing.T) {
	const size = int64(128000)
	history := denseToolHistory(strings.Repeat("x", 40000))
	s := &session{history: history}
	raw := estimatePromptTokens(history) + toolSchemaBytes(s.toolList)/bytesPerToken
	if raw >= coldTarget(size) {
		t.Fatalf("precondition: raw estimate %d is not under the cold target %d", raw, coldTarget(size))
	}
	result := s.maskColdLocked(size)
	if result.saved != 0 {
		t.Fatalf("maskColdLocked saved %d tokens, want an uncalibrated history under target left alone", result.saved)
	}
	if len(s.history) != len(history) || s.history[3].Content != history[3].Content {
		t.Fatal("maskColdLocked rewrote an uncalibrated history under target")
	}
}
