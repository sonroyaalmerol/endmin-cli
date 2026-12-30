package inprocess

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

func compactionTools() []llm.ToolSpec {
	return []llm.ToolSpec{{
		Name:        "read",
		Description: prompt.Content("Read a file"),
		Parameters:  json.RawMessage(`{"type":"object"}`),
	}}
}

func compactionSize(target int64, tools []llm.ToolSpec) int64 {
	return 2 * (target + contextbudget.PromptTokens(nil, tools))
}

func TestRecordPromptTokensKeepsReportedCountsAndEstimatesTheRest(t *testing.T) {
	s := &session{history: []llm.Message{{Role: "user", Content: "hello"}}}
	estimated := contextbudget.PromptTokens(s.history, nil)
	if estimated == 42 || estimated == 0 {
		t.Fatalf("PromptTokens = %d, want a value distinct from the reported 42", estimated)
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

func TestCompactHistoryKeepsUserMessagesWhenItDropsOldTurns(t *testing.T) {
	tools := compactionTools()
	history := denseTurnHistory(strings.Repeat("x", 4000), "never touch the generated files")
	s := &session{history: history, toolList: tools}
	const target = int64(600)
	out := s.compactHistory(context.Background(), s.budgetLocked(compactionSize(target, tools)), watermarkTrigger)
	if got := contextbudget.PromptTokens(out, nil); got > target {
		t.Fatalf("compactHistory left %d tokens, want at most %d", got, target)
	}
	if out[0].Role != "system" {
		t.Fatalf("first message = %+v, want the system prompt", out[0])
	}
	if last := out[len(out)-1]; !sameMessage(last, history[len(history)-1]) {
		t.Fatalf("last message = %+v, want the newest turn kept", last)
	}
	corrections := 0
	for _, message := range out {
		if message.Content == "never touch the generated files" {
			corrections++
		}
	}
	if corrections != 3 {
		t.Fatalf("kept %d user corrections, want all 3 because only the model's own turns may be dropped", corrections)
	}
	must.Equal(t, s.compactionGen, 1)
}

func TestCompactHistoryClipsALoneOversizedTurn(t *testing.T) {
	tools := compactionTools()
	content := strings.Repeat("c", 12000)
	history := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "task"},
		{Role: "assistant", Content: content},
	}
	s := &session{history: history, toolList: tools}
	target := int64(300)
	out := s.compactHistory(context.Background(), s.budgetLocked(compactionSize(target, tools)), watermarkTrigger)
	if last := out[len(out)-1]; len(last.Content) >= len(content) || !strings.Contains(last.Content, savedNote) {
		t.Fatalf("final content = %d bytes, want it clipped", len(last.Content))
	}
	if got := contextbudget.PromptTokens(out, nil); got > target {
		t.Fatalf("compactHistory left %d tokens, want at most %d", got, target)
	}
}

func TestDialEnvFallsBackToProcessEnvironment(t *testing.T) {
	got := dialEnv(nil, []acp.EnvVar{{Name: "EXTRA", Value: "1"}})
	want := append(os.Environ(), "EXTRA=1")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %v, want %v", got, want)
	}
}

func TestApplyingAHistoryWithoutANewGenerationRescalesTheCalibration(t *testing.T) {
	history := denseToolHistory(strings.Repeat("x", 4000))
	s := &session{history: history}
	raw := contextbudget.PromptTokens(history, nil)
	s.recordPromptTokens(raw * 2)
	shorter := history[:4]
	s.applyHistoryLocked(shorter, false)
	if len(s.history) != len(shorter) {
		t.Fatalf("history = %d messages, want the applied %d", len(s.history), len(shorter))
	}
	if got, want := s.promptTokens(), contextbudget.PromptTokens(shorter, nil)*2; got != want {
		t.Fatalf("promptTokens = %d, want the calibration carried to the new history as %d", got, want)
	}
	if s.compactionGen != 0 {
		t.Fatalf("compactionGen = %d, want 0 because the client must not re-inject memory", s.compactionGen)
	}
}

func editAfterALargeRead(t *testing.T) ([]llm.Message, []llm.ToolCall, []llm.Message) {
	t.Helper()
	spill.Use(spill.Dir(t.TempDir()))
	history := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "task"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "read", Name: "read_file", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "read", Content: strings.Repeat("x", 40000)},
	}
	calls := []llm.ToolCall{{ID: "edit", Name: "edit_file", Arguments: `{"path":"a.go"}`}}
	results := []llm.Message{{Role: "tool", ToolCallID: "edit", Content: "ok"}}
	return history, calls, results
}

func TestASessionRetiresAReadOfAnEditedFile(t *testing.T) {
	history, calls, results := editAfterALargeRead(t)
	s := &session{}
	out := s.policy().AfterEdits(history, calls, results)
	if len(out[3].Content) >= len(history[3].Content) {
		t.Fatalf("read result = %d bytes, want the superseded read retired", len(out[3].Content))
	}
}

func TestASessionThatKeepsStaleReadsLeavesAReadOfAnEditedFile(t *testing.T) {
	history, calls, results := editAfterALargeRead(t)
	s := &session{keepStaleReads: true}
	out := s.policy().AfterEdits(history, calls, results)
	if out[3].Content != history[3].Content {
		t.Fatalf("read result = %d bytes, want the %d byte read kept", len(out[3].Content), len(history[3].Content))
	}
}

// savedNote is in every cut that saved the whole text.
const savedNote = "is saved at"

func denseTurnHistory(reply, request string) []llm.Message {
	history := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "task"},
	}
	for range 3 {
		history = append(history,
			llm.Message{Role: "assistant", Content: reply},
			llm.Message{Role: "user", Content: request},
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
	blob := strings.Repeat("x", 38600)
	history := denseTurnHistory(blob, blob)
	s := &session{history: history, toolList: tools}
	raw := contextbudget.PromptTokens(history, tools)
	if raw >= size/2 || observed <= size*80/100 {
		t.Fatalf("precondition: raw estimate %d and observed %d do not describe a dense prompt over the watermark", raw, observed)
	}
	s.recordPromptTokens(observed)
	out := s.compactHistory(context.Background(), s.budgetLocked(size), watermarkTrigger)
	if len(out) >= len(history) {
		t.Fatalf("compactHistory left %d messages, want the calibrated target to drop old turns from %d", len(out), len(history))
	}
	if got := s.promptTokens(); got > size/2 {
		t.Fatalf("promptTokens after compaction = %d, want at most %d", got, size/2)
	}
	after := contextbudget.PromptTokens(s.history, tools)
	if got, want := s.promptTokens(), after*observed/raw; got != want {
		t.Fatalf("promptTokens after compaction = %d, want the calibrated estimate %d", got, want)
	}
}

func TestCompactHistoryLeavesUncalibratedHistoryWithinBudget(t *testing.T) {
	const size = int64(128000)
	tools := compactionTools()
	blob := strings.Repeat("x", 38600)
	history := denseTurnHistory(blob, blob)
	s := &session{history: history, toolList: tools}
	raw := contextbudget.PromptTokens(history, tools)
	if raw >= size/2 {
		t.Fatalf("precondition: raw estimate %d exceeds the uncalibrated target", raw)
	}
	out := s.compactHistory(context.Background(), s.budgetLocked(size), watermarkTrigger)
	if len(out) != len(history) {
		t.Fatalf("compactHistory left %d messages, want the uncalibrated history unchanged at %d", len(out), len(history))
	}
	if got := s.promptTokens(); got != raw {
		t.Fatalf("promptTokens = %d, want the raw estimate %d", got, raw)
	}
	if s.compactionGen != 0 {
		t.Fatalf("compactionGen = %d, want 0 because unchanged history is not a compaction", s.compactionGen)
	}
}

func TestCompactHistoryIgnoresObservationBelowEstimate(t *testing.T) {
	const size = int64(128000)
	tools := compactionTools()
	blob := strings.Repeat("x", 38600)
	history := denseTurnHistory(blob, blob)
	s := &session{history: history, toolList: tools}
	raw := contextbudget.PromptTokens(history, tools)
	s.recordPromptTokens(raw / 2)
	out := s.compactHistory(context.Background(), s.budgetLocked(size), watermarkTrigger)
	if len(out) != len(history) {
		t.Fatalf("compactHistory left %d messages, want an observation below the estimate to keep the history at %d", len(out), len(history))
	}
	if got := s.promptTokens(); got != raw {
		t.Fatalf("promptTokens = %d, want the unclamped raw estimate %d", got, raw)
	}
	if s.compactionGen != 0 {
		t.Fatalf("compactionGen = %d, want 0 because unchanged history is not a compaction", s.compactionGen)
	}
}

func TestMaskColdLockedCalibratesAgainstObservedPromptTokens(t *testing.T) {
	const size = int64(128000)
	history := denseToolHistory(strings.Repeat("x", 40000))
	s := &session{history: history}
	raw := contextbudget.PromptTokens(history, nil)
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
	after := contextbudget.PromptTokens(s.history, nil)
	if got, want := s.promptTokens(), after*observed/raw; got != want {
		t.Fatalf("promptTokens after masking = %d, want the calibrated estimate %d", got, want)
	}
}

func TestMaskColdLockedLeavesUncalibratedHistoryUnderBudget(t *testing.T) {
	const size = int64(128000)
	history := denseToolHistory(strings.Repeat("x", 40000))
	s := &session{history: history}
	raw := contextbudget.PromptTokens(history, nil)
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
