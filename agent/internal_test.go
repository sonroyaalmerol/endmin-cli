package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"
)

func TestToolKind(t *testing.T) {
	cases := map[string]string{
		"read":             acp.ToolKindRead,
		"read_file":        acp.ToolKindRead,
		"workflow_read":    acp.ToolKindRead,
		"ls":               acp.ToolKindSearch,
		"glob_files":       acp.ToolKindSearch,
		"grep_search":      acp.ToolKindSearch,
		"codegraph_search": acp.ToolKindSearch,
		"edit":             acp.ToolKindEdit,
		"write":            acp.ToolKindEdit,
		"apply_patch":      acp.ToolKindEdit,
		"bash":             acp.ToolKindExecute,
		"web_fetch":        acp.ToolKindFetch,
		"web_search":       acp.ToolKindSearch,
		"unknown_tool":     acp.ToolKindOther,
		"":                 acp.ToolKindOther,
	}
	for name, want := range cases {
		if got := toolKind(name); got != want {
			t.Fatalf("toolKind(%q) = %q, want %q", name, got, want)
		}
	}
}

func newBenchRuntime(tb testing.TB) (*Runtime, *Session) {
	tb.Helper()
	done := make(chan struct{})
	rt := &Runtime{
		bus:      base.NewBus[Event](256),
		done:     done,
		sessions: make(map[string]*Session),
	}
	rt.perms = newPermissionBroker(DefaultPermissionTimeout, done, rt.emit)
	rt.SetPolicy(PolicyFunc(func(context.Context, PermissionRequest) (Decision, error) {
		return Decision{Verdict: VerdictAllow}, nil
	}))
	session := &Session{rt: rt, id: "session-bench", cwd: tb.TempDir()}
	rt.sessions[session.id] = session
	return rt, session
}

func benchFileContent(size int) []byte {
	if size <= 0 {
		return nil
	}
	line := []byte("0123456789abcdef\n")
	return bytes.Repeat(line, size/len(line)+1)
}

func writeBenchFile(tb testing.TB, session *Session, size int) []byte {
	tb.Helper()
	content := benchFileContent(size)
	if err := os.WriteFile(filepath.Join(session.Cwd(), "large.txt"), content, 0o644); err != nil {
		tb.Fatal(err)
	}
	return content
}

func BenchmarkReadTextFile(b *testing.B) {
	rt, session := newBenchRuntime(b)
	writeBenchFile(b, session, 1<<20)
	line, limit := 2, 1024
	cases := []struct {
		name string
		req  acp.ReadTextFileParams
	}{
		{name: "full", req: acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt"}},
		{name: "lines", req: acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt", Line: &line, Limit: &limit}},
	}
	ctx := context.Background()
	for _, testCase := range cases {
		b.Run(testCase.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := rt.readTextFile(ctx, testCase.req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkWriteTextFile(b *testing.B) {
	rt, session := newBenchRuntime(b)
	req := acp.WriteTextFileParams{SessionID: session.ID(), Path: "large.txt", Content: strings.Repeat("x", 1<<20)}
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(req.Content)))
	for b.Loop() {
		if err := rt.writeTextFile(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

// compactionTools is the tool list the framing charge is derived from. The spec
// is short so the expected numbers stay readable:
// len("read")+len("Read a file")+len(`{"type":"object"}`)+compactFramingBytes.
func compactionTools() []llm.ToolSpec {
	return []llm.ToolSpec{{
		Name:        "read",
		Description: "Read a file",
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

func TestEstimatePromptBytesCountsFieldsAndFraming(t *testing.T) {
	history := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "tool", Content: "out", ToolCallID: "call_1", Name: "read"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "call_1", Name: "read", Arguments: "{}"}}},
	}
	message := int64(len("system") + len("sys") + compactFramingBytes)
	withID := int64(len("tool") + len("out") + len("call_1") + len("read") + compactFramingBytes)
	call := int64(len("assistant") + compactFramingBytes + len("call_1") + len("read") + len("{}") + compactFramingBytes)
	want := message + withID + call
	if got := estimatePromptBytes(history); got != want {
		t.Fatalf("estimatePromptBytes = %d, want %d", got, want)
	}
	if got := estimatePromptTokens(history); got != want/bytesPerToken {
		t.Fatalf("estimatePromptTokens = %d, want %d", got, want/bytesPerToken)
	}
	if got := estimatePromptBytes(nil); got != 0 {
		t.Fatalf("estimatePromptBytes(nil) = %d, want 0", got)
	}
}

func TestToolSchemaBytesCountsFieldsAndFraming(t *testing.T) {
	tools := compactionTools()
	want := int64(len("read") + len("Read a file") + len(`{"type":"object"}`) + compactFramingBytes)
	if got := toolSchemaBytes(tools); got != want {
		t.Fatalf("toolSchemaBytes = %d, want %d", got, want)
	}
	if got := toolSchemaBytes(nil); got != 0 {
		t.Fatalf("toolSchemaBytes(nil) = %d, want 0", got)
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

func TestRecentTurnStartReturnsZeroWithoutAssistantTurns(t *testing.T) {
	for _, history := range [][]llm.Message{
		nil,
		{{Role: "system", Content: "sys"}, {Role: "user", Content: "task"}, {Role: "tool", ToolCallID: "call_1", Content: "out"}},
	} {
		if got := recentTurnStart(history); got != 0 {
			t.Fatalf("recentTurnStart = %d, want 0 for %+v", got, history)
		}
	}
}

func TestRecentTurnStartOpensTheWindowOnAShortHistory(t *testing.T) {
	// A single assistant turn opens the verbatim window, so the tool output that
	// precedes it can be compacted instead of waiting for a fifth turn.
	history := []llm.Message{
		{Role: "user", Content: "task"},
		{Role: "tool", ToolCallID: "call_1", Content: "out"},
		{Role: "assistant", Content: "done"},
	}
	if got := recentTurnStart(history); got != 2 {
		t.Fatalf("recentTurnStart = %d, want the newest assistant index 2", got)
	}
}

func TestRecentTurnStartKeepsTheNewestFourTurns(t *testing.T) {
	history := []llm.Message{{Role: "user", Content: "task"}}
	for range compactKeepTurns + 2 {
		history = append(history, llm.Message{Role: "assistant", Content: "a"})
	}
	// The assistant turns sit at 1..6, so the window opens on index 3 to keep the
	// newest compactKeepTurns of them verbatim.
	if got := recentTurnStart(history); got != 3 {
		t.Fatalf("recentTurnStart = %d, want 3", got)
	}
	if history[recentTurnStart(history)].Role != "assistant" {
		t.Fatalf("the window must open on an assistant message: %+v", history)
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

func TestDropOldTurnsKeepsTheSystemPromptAndWholeGroups(t *testing.T) {
	history := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: strings.Repeat("u", 400)},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "call_1", Name: "read", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "call_1", Content: strings.Repeat("t", 400)},
		{Role: "user", Content: "final"},
	}
	// The first drop leaves the assistant and its tool result together.
	out := dropOldTurns(history, 200)
	if len(out) != 4 || out[0].Role != "system" || out[1].Role != "assistant" || out[2].ToolCallID != "call_1" {
		t.Fatalf("dropOldTurns = %+v, want the system prompt plus the paired turn", out)
	}
	if estimatePromptTokens(out) > 200 {
		t.Fatalf("dropOldTurns left %d tokens, want at most 200", estimatePromptTokens(out))
	}
	// A tighter budget also drops the answering tool result, never the assistant
	// alone.
	out = dropOldTurns(history, 100)
	if len(out) != 2 || out[0].Role != "system" || out[1].Content != "final" {
		t.Fatalf("dropOldTurns = %+v, want only the system prompt and the final group", out)
	}
}

func TestDropOldTurnsLeavesAFittingHistoryAlone(t *testing.T) {
	history := compactionRun(strings.Repeat("x", 400))
	out := dropOldTurns(history, 1<<20)
	if &out[0] != &history[0] {
		t.Fatal("a history already within budget must be returned unchanged")
	}
	// The final group survives even when it is alone over budget, so the model
	// still sees what it just asked and answered.
	out = dropOldTurns(history, 1)
	if out[len(out)-1].Content != "a4" {
		t.Fatalf("the final group was dropped: %+v", out)
	}
	if len(out) >= len(history) {
		t.Fatalf("dropOldTurns left %d messages, want fewer than %d", len(out), len(history))
	}
}

func TestTurnGroupsPairsToolResultsWithTheirCallIDs(t *testing.T) {
	history := []llm.Message{
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "call_1"}, {ID: "call_2"}}},
		{Role: "tool", ToolCallID: "call_1", Content: "a"},
		{Role: "tool", ToolCallID: "call_2", Content: "b"},
		{Role: "tool", ToolCallID: "call_9", Content: "stray"},
		{Role: "user", Content: "go"},
	}
	want := []int{3, 1, 1}
	if got := turnGroups(history); !slices.Equal(got, want) {
		t.Fatalf("turnGroups = %v, want %v", got, want)
	}
	if got := turnGroups(nil); len(got) != 0 {
		t.Fatalf("turnGroups(nil) = %v, want no groups", got)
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

func TestLargestBlobPicksTheBiggestReplayableString(t *testing.T) {
	if index, call, size := largestBlob(nil); index != -1 || call != -1 || size != 0 {
		t.Fatalf("largestBlob(nil) = %d/%d/%d, want -1/-1/0", index, call, size)
	}
	if index, call, size := largestBlob([]llm.Message{{Role: "user"}, {Role: "assistant"}}); index != -1 || call != -1 || size != 0 {
		t.Fatalf("largestBlob of an empty history = %d/%d/%d, want -1/-1/0", index, call, size)
	}
	history := []llm.Message{
		{Role: "user", Content: strings.Repeat("u", 20)},
		{Role: "assistant", Content: "a", ToolCalls: []llm.ToolCall{{ID: "call_1", Arguments: strings.Repeat("j", 40)}}},
	}
	index, call, size := largestBlob(history)
	if index != 1 || call != 0 || size != 40 {
		t.Fatalf("largestBlob = %d/%d/%d, want the tool arguments at 1/0/40", index, call, size)
	}
	// A message content wins when it is bigger than every tool argument.
	history[0].Content = strings.Repeat("u", 60)
	if index, call, size := largestBlob(history); index != 0 || call != -1 || size != 60 {
		t.Fatalf("largestBlob = %d/%d/%d, want the content at 0/-1/60", index, call, size)
	}
}

func TestClipBlobClipsContentAndClonesToolCalls(t *testing.T) {
	content := strings.Repeat("c", 100)
	arguments := strings.Repeat("j", 100)
	calls := []llm.ToolCall{{ID: "call_1", Arguments: arguments}}
	history := []llm.Message{
		{Role: "user", Content: content},
		{Role: "assistant", ToolCalls: calls},
	}
	out := clipBlob(history, 0, -1, 40)
	if want := 100 - 40; len(out[0].Content) != want || !strings.HasSuffix(out[0].Content, clippedTextNote) {
		t.Fatalf("clipped content = %d bytes, want %d ending in the note", len(out[0].Content), want)
	}
	if history[0].Content != content {
		t.Fatal("clipBlob mutated the caller's message content")
	}
	if &out[0] == &history[0] {
		t.Fatal("clipBlob must return a clone")
	}
	out = clipBlob(history, 1, 0, 40)
	if want := 100 - 40; len(out[1].ToolCalls[0].Arguments) != want {
		t.Fatalf("clipped arguments = %d bytes, want %d", len(out[1].ToolCalls[0].Arguments), want)
	}
	if calls[0].Arguments != arguments {
		t.Fatal("clipBlob mutated the caller's tool calls")
	}
	if &out[1].ToolCalls[0] == &history[1].ToolCalls[0] {
		t.Fatal("clipBlob must clone the tool-call slice before writing to it")
	}
}

func TestClipTextRetreatsToARuneBoundary(t *testing.T) {
	text := strings.Repeat("é", 100) // 200 bytes, two per rune
	// excess 181 leaves 19 bytes, so the cut lands on index 7 — the second byte
	// of the fourth rune — and has to retreat to 6.
	got := clipText(text, int64(len(text)-19))
	if !strings.HasSuffix(got, clippedTextNote) {
		t.Fatalf("clipText = %q, want the truncation note", got)
	}
	// The cut retreats onto a rune boundary, so the result is one byte shorter
	// than the limit rather than a broken rune.
	if want := text[:6] + clippedTextNote; got != want {
		t.Fatalf("clipText = %q, want %q", got, want)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("clipText split a multi-byte rune: %q", got)
	}
	for _, excess := range []int64{int64(len(text) - len(clippedTextNote)), int64(len(text) - 3), int64(len(text))} {
		if got := clipText(text, excess); got != clippedTextNote {
			t.Fatalf("clipText with excess %d = %q, want only the note", excess, got)
		}
	}
}

func TestClipOversizedTurnsClipsContent(t *testing.T) {
	content := strings.Repeat("c", 4000)
	history := []llm.Message{{Role: "user", Content: content}}
	out := clipOversizedTurns(history, 500)
	if estimatePromptTokens(out) > 500 {
		t.Fatalf("clipOversizedTurns left %d tokens, want at most 500", estimatePromptTokens(out))
	}
	if len(out[0].Content) >= len(content) || !strings.HasSuffix(out[0].Content, clippedTextNote) {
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

func TestCompactHistoryCompactsToolOutputOnly(t *testing.T) {
	tools := compactionTools()
	history := compactionRun(strings.Repeat("x", 400))
	s := &session{history: history, toolList: tools}
	out := s.compactHistory(1 << 20)
	if len(out) != len(history) {
		t.Fatalf("compactHistory dropped %d messages, want pass 1 to keep every message", len(history)-len(out))
	}
	if out[3].Content != compactedToolPlaceholder {
		t.Fatalf("tool output = %q, want the placeholder", out[3].Content)
	}
	for i, message := range out {
		if i == 3 {
			continue
		}
		if !sameMessage(message, history[i]) {
			t.Fatalf("message %d = %+v, want %+v", i, message, history[i])
		}
	}
	if s.compactionGen != 1 {
		t.Fatalf("compactionGen = %d, want 1", s.compactionGen)
	}
	framing := toolSchemaBytes(tools) / 4
	if want := estimatePromptTokens(s.history) + framing; s.lastPromptTokens != want {
		t.Fatalf("lastPromptTokens = %d, want %d", s.lastPromptTokens, want)
	}
	if &out[0] == &s.history[0] {
		t.Fatal("compactHistory must return a clone")
	}
}

func TestCompactHistoryDropsOldTurnsAfterCompacting(t *testing.T) {
	tools := compactionTools()
	history := compactionRun(strings.Repeat("x", 400))
	s := &session{history: history, toolList: tools}
	target := int64(60)
	out := s.compactHistory(compactionSize(target, tools))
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
	content := strings.Repeat("c", 1200)
	history := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "task"},
		{Role: "assistant", Content: "hello"},
		{Role: "user", Content: "more"},
		{Role: "assistant", Content: content},
	}
	s := &session{history: history, toolList: tools}
	target := int64(30)
	out := s.compactHistory(compactionSize(target, tools))
	if len(out) != 2 || out[0].Role != "system" {
		t.Fatalf("compactHistory = %+v, want the system prompt and the final turn", out)
	}
	if last := out[1]; len(last.Content) >= len(content) || !strings.HasSuffix(last.Content, clippedTextNote) {
		t.Fatalf("final content = %d bytes, want pass 3 to clip it", len(last.Content))
	}
	if got := estimatePromptTokens(out); got > target {
		t.Fatalf("compactHistory left %d tokens, want at most %d", got, target)
	}
	if s.compactionGen != 1 {
		t.Fatalf("compactionGen = %d, want 1", s.compactionGen)
	}
}

func TestCompactHistoryKeepsTheGenerationOnANoOp(t *testing.T) {
	tools := compactionTools()
	s := &session{history: []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "task"},
		{Role: "assistant", Content: "hi"},
	}, toolList: tools}
	before := slices.Clone(s.history)
	out := s.compactHistory(1 << 20)
	if !slices.EqualFunc(out, before, sameMessage) {
		t.Fatalf("compactHistory rewrote a fitting history: %+v", out)
	}
	if s.compactionGen != 0 {
		t.Fatalf("compactionGen = %d, want it unchanged when nothing was compacted", s.compactionGen)
	}
	if &out[0] == &s.history[0] {
		t.Fatal("compactHistory must return a clone even when it changes nothing")
	}
	framing := toolSchemaBytes(tools) / 4
	if want := estimatePromptTokens(s.history) + framing; s.lastPromptTokens != want {
		t.Fatalf("lastPromptTokens = %d, want %d", s.lastPromptTokens, want)
	}
}

func TestDialEnvUsesBaseAndAppendsServerEnv(t *testing.T) {
	base := []string{"PATH=/bin", "TMPDIR=/scratch"}
	got := dialEnv(base, []acp.EnvVar{{Name: "TMPDIR", Value: "/server"}, {Name: "EXTRA", Value: "1"}})
	want := []string{"PATH=/bin", "TMPDIR=/scratch", "TMPDIR=/server", "EXTRA=1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(base, []string{"PATH=/bin", "TMPDIR=/scratch"}) {
		t.Fatalf("base env was mutated: %v", base)
	}
}

func TestDialEnvFallsBackToProcessEnvironment(t *testing.T) {
	got := dialEnv(nil, []acp.EnvVar{{Name: "EXTRA", Value: "1"}})
	want := append(os.Environ(), "EXTRA=1")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %v, want %v", got, want)
	}
}

func referenceSliceLines(content string, line, limit *int) string {
	lines := strings.Split(content, "\n")
	start := 0
	if line != nil && *line > 1 {
		start = *line - 1
	}
	if start > len(lines) {
		start = len(lines)
	}
	end := len(lines)
	if limit != nil && *limit >= 0 && start+*limit < end {
		end = start + *limit
	}
	return strings.Join(lines[start:end], "\n")
}

func TestSliceLinesMatchesSplitJoin(t *testing.T) {
	contents := []string{
		"",
		"a",
		"a\n",
		"a\nb",
		"a\nb\n",
		"a\nb\nc\n",
		"a\nb\nc",
		"\n\n\n",
		"one\r\ntwo\r\nthree",
		strings.Repeat("line\n", 40),
	}
	lines := []*int{nil, new(-3), new(-1), new(0), new(1), new(2), new(3), new(4), new(5), new(41), new(1000)}
	limits := []*int{nil, new(-5), new(-1), new(0), new(1), new(2), new(3), new(4), new(1000)}
	for _, content := range contents {
		for _, line := range lines {
			for _, limit := range limits {
				want := referenceSliceLines(content, line, limit)
				got := sliceLines(content, line, limit)
				if got != want {
					t.Fatalf("content=%q line=%v limit=%v got=%q want=%q", content, showPtr(line), showPtr(limit), got, want)
				}
				if len(want) > 0 && len(got) > 0 {
					if got[0] != want[0] || got[len(got)-1] != want[len(want)-1] {
						t.Fatalf("content=%q line=%v limit=%v boundaries differ", content, showPtr(line), showPtr(limit))
					}
				}
			}
		}
	}
}

func TestSliceLinesSharesContent(t *testing.T) {
	content := "alpha\nbeta\ngamma\n"
	start, limit := 2, 1
	if got := sliceLines(content, &start, &limit); got != "beta" {
		t.Fatalf("got = %q", got)
	}
	limit = 1
	got := sliceLines(content, nil, &limit)
	if got != "alpha" {
		t.Fatalf("got = %q", got)
	}
	if reflect.ValueOf(got).Pointer() != reflect.ValueOf(content).Pointer() {
		t.Fatal("line slice does not share the content buffer")
	}
}

func showPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func TestScratchEnvReplacesTempVariables(t *testing.T) {
	env := scratchEnv([]string{"PATH=/bin", "TMPDIR=/old", "TMP=/old-tmp", "OTHER=1"}, "/scratch")
	want := []string{"PATH=/bin", "OTHER=1", "TMPDIR=/scratch", "TMP=/scratch", "TEMP=/scratch"}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("env = %v, want %v", env, want)
	}
}

func TestScratchEnvStartsFromProcessEnvironment(t *testing.T) {
	env := scratchEnv(nil, "/scratch")
	counts := map[string]int{}
	for _, entry := range env {
		key := entry
		if before, _, ok := strings.Cut(entry, "="); ok {
			key = before
		}
		counts[key]++
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		if counts[key] != 1 {
			t.Fatalf("%s appears %d times in %v", key, counts[key], env)
		}
	}
	if len(os.Environ()) > 0 && counts["PATH"] == 0 {
		t.Fatal("the process environment was dropped")
	}
}

type fakeVirtual struct {
	files map[string][]byte
}

func (f fakeVirtual) Contains(path string) bool {
	_, ok := f.files[path]
	return ok
}

func (f fakeVirtual) ReadFile(path string) ([]byte, error) {
	data, ok := f.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return data, nil
}

func TestVirtualFSReadAndWrite(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	agentDir := filepath.Join(root, "agent")
	runtime := &Runtime{sessions: map[string]*Session{}}
	session := &Session{rt: runtime, id: "s1", cwd: workDir}
	runtime.sessions["s1"] = session
	path := filepath.Join(agentDir, "workflows", "endmin", "runs", "run-abc123", "task.md")
	runtime.SetVirtualFS(fakeVirtual{files: map[string][]byte{path: []byte("one\ntwo\nthree\n")}})

	full, err := runtime.readTextFile(context.Background(), acp.ReadTextFileParams{SessionID: "s1", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if full.Content != "one\ntwo\nthree\n" {
		t.Fatalf("content = %q", full.Content)
	}
	line, limit := 2, 1
	window, err := runtime.readTextFile(context.Background(), acp.ReadTextFileParams{SessionID: "s1", Path: path, Line: &line, Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	if window.Content != "two" {
		t.Fatalf("window = %q, want %q", window.Content, "two")
	}

	err = runtime.writeTextFile(context.Background(), acp.WriteTextFileParams{SessionID: "s1", Path: path, Content: "changed"})
	if err == nil || !errors.Is(err, ErrVirtualWrite) || !strings.Contains(err.Error(), "workflow_read") {
		t.Fatalf("virtual write = %v, want ErrVirtualWrite naming workflow_read", err)
	}
	if _, err := runtime.readTextFile(context.Background(), acp.ReadTextFileParams{SessionID: "s1", Path: filepath.Join(agentDir, "workflows", "endmin", "missing.md")}); err == nil {
		t.Fatal("a missing virtual file must not fall through to the disk read")
	}
}

func skipAllocProofUnderRace(t *testing.T) {
	t.Helper()
	if base.RaceEnabled {
		t.Skip("sync.Pool is unreliable under -race")
	}
}

func stringWithin(outer, inner string) bool {
	if len(outer) == 0 || len(inner) == 0 {
		return false
	}
	start := uintptr(unsafe.Pointer(unsafe.StringData(outer)))
	end := start + uintptr(len(outer))
	pos := uintptr(unsafe.Pointer(unsafe.StringData(inner)))
	return pos >= start && pos+uintptr(len(inner)) <= end
}

func TestZeroCopyReadTextFile(t *testing.T) {
	skipAllocProofUnderRace(t)
	rt, session := newBenchRuntime(t)
	content := writeBenchFile(t, session, 1<<20)
	size := int64(len(content))
	ctx := context.Background()
	fullReq := acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt"}
	full, err := rt.readTextFile(ctx, fullReq)
	if err != nil {
		t.Fatal(err)
	}
	if full.Content != string(content) {
		t.Fatal("full read content mismatch")
	}
	fullResult := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := rt.readTextFile(ctx, fullReq); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := fullResult.AllocedBytesPerOp(); got >= size*5/4 {
		t.Fatalf("full read allocated %d bytes per op, want < %d", got, size*5/4)
	}

	line, limit := 2, 1<<30
	slicedReq := acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt", Line: &line, Limit: &limit}
	sliced, err := rt.readTextFile(ctx, slicedReq)
	if err != nil {
		t.Fatal(err)
	}
	direct := sliceLines(full.Content, &line, &limit)
	if sliced.Content != direct {
		t.Fatal("line read content mismatch")
	}
	if !stringWithin(full.Content, direct) {
		t.Fatal("sliceLines copied instead of sharing the content buffer")
	}
	slicedResult := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := rt.readTextFile(ctx, slicedReq); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := slicedResult.AllocedBytesPerOp(); got >= size*5/4 {
		t.Fatalf("line read allocated %d bytes per op, want < %d", got, size*5/4)
	}
}

func TestZeroCopyWriteTextFile(t *testing.T) {
	skipAllocProofUnderRace(t)
	rt, session := newBenchRuntime(t)
	content := strings.Repeat("x", 1<<20)
	req := acp.WriteTextFileParams{SessionID: session.ID(), Path: "large.txt", Content: content}
	ctx := context.Background()
	if err := rt.writeTextFile(ctx, req); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(session.Cwd(), "large.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(written, []byte(content)) {
		t.Fatal("written content mismatch")
	}
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := rt.writeTextFile(ctx, req); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := result.AllocedBytesPerOp(); got >= 64<<10 {
		t.Fatalf("writeTextFile allocated %d bytes per op, want < %d", got, 64<<10)
	}
}
