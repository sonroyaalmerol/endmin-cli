package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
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
	rt.perms = newPermissionBroker(func() time.Duration { return DefaultPermissionTimeout }, done, rt.emit)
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

func TestWriteTracksOnlySuccessfulWrites(t *testing.T) {
	rt, session := newBenchRuntime(t)
	session.files = edit.New()
	path := filepath.Join(session.Cwd(), "file")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	req := acp.WriteTextFileParams{SessionID: session.ID(), Path: "file", Content: "first"}
	if err := rt.writeTextFile(t.Context(), req); err == nil || session.files.Knows(path) {
		t.Fatal("failed write recorded")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := rt.writeTextFile(t.Context(), req); err != nil || !session.files.Knows(path) {
		t.Fatalf("successful write missing from ledger: %v", err)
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
	out := s.compactHistory(context.Background(), compactionSize(target, tools), "watermark")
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
		strings.Repeat("z", 10000) + "\nend",
	}
	lines := []*int{nil, new(-3), new(-1), new(0), new(1), new(2), new(3), new(4), new(5), new(41), new(1000)}
	limits := []*int{nil, new(-5), new(-1), new(0), new(1), new(2), new(3), new(4), new(1000)}
	for _, content := range contents {
		for _, line := range lines {
			for _, limit := range limits {
				want := referenceSliceLines(content, line, limit)
				if limit != nil && *limit >= 0 {
					streamed, err := readLines(strings.NewReader(content), line, *limit)
					if err != nil || streamed != want {
						t.Fatalf("streamed lines %v %v: got %q, %v, want %q", showPtr(line), showPtr(limit), streamed, err, want)
					}
				}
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

// agyUsageJSON is the shape `agy usage --json` printed for a real account.
const agyUsageJSON = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
	`{"name":"Gemini Models","description":"Models within this group: Gemini 4 Neon, Gemini 4 Carbon, Orchestrator (Neon), Orchestrator (Carbon)","buckets":[` +
	`{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.538,"reset_time":"2026-12-19T22:12:06Z"},` +
	`{"id":"gemini-5h","window":"5h","remaining_fraction":0.867,"reset_time":"2026-12-15T05:03:46Z"}]},` +
	`{"name":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5, Claude Sonnet 5.5","buckets":[` +
	`{"id":"3p-weekly","window":"weekly","remaining_fraction":1},{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}`

func TestAgyQuotaMatchesModelIdsToTheirGroup(t *testing.T) {
	groups, err := parseAgyQuota([]byte(agyUsageJSON))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"gemini-4-neon-high":           "Gemini Models",
		"gemini-pro-orchestrator-neon": "Gemini Models",
		// Listed only as "Orchestrator (Carbon)": the group name's family word
		// still places it.
		"gemini-pro-orchestrator": "Gemini Models",
		"claude-opus-5-5-low":     "Claude and GPT models",
		"gpt-6-mini":              "Claude and GPT models",
	}
	for id, want := range cases {
		group, ok := QuotaFor(groups, id)
		if !ok || group.Name != want {
			t.Errorf("QuotaFor(%q) = %q, %v; want %q", id, group.Name, ok, want)
		}
	}
	if _, ok := QuotaFor(groups, "llama-5"); ok {
		t.Error("a model of no listed family must have no quota")
	}
	gemini, _ := QuotaFor(groups, "gemini-4-neon-high")
	if len(gemini.Buckets) != 2 || gemini.Buckets[1].Window != "5h" || gemini.Buckets[1].Remaining != 0.867 || gemini.Buckets[1].Reset.IsZero() {
		t.Fatalf("buckets = %+v", gemini.Buckets)
	}
}

type quotaDoer func(*http.Request) (*http.Response, error)

func (d quotaDoer) Do(req *http.Request) (*http.Response, error) { return d(req) }

type quotaSecrets map[string]string

func (s quotaSecrets) Secret(name string) (string, bool, error) {
	value, ok := s[name]
	return value, ok, nil
}

func TestAPIQuotaReadsEachPlanEndpoint(t *testing.T) {
	cases := []struct {
		name, baseURL, wantURL, body string
		want                         []QuotaBucket
	}{
		{
			name:    "ollama-cloud",
			baseURL: "https://ollama.com/v1",
			wantURL: "https://ollama.com/api/balance",
			body:    `{"included":{"session":{"remaining_percent":96.5,"resets_at":"2026-12-15T07:00:00Z"},"weekly":{"remaining_percent":69.4,"resets_at":"2026-12-21T00:00:00Z"}},"purchased":{"balance_usd":0}}`,
			want:    []QuotaBucket{{Window: "session", Remaining: 0.965}, {Window: "weekly", Remaining: 0.694}},
		},
		{
			name:    "opencode-go",
			baseURL: "https://opencode.ai/inference/go/v1",
			wantURL: "https://opencode.ai/zen/go/v1/usage",
			body:    `{"usage":{"rolling":{"status":"ok","percent":98,"resetsAt":"2026-10-07T22:03:52.000Z"},"weekly":{"status":"ok","percent":39,"resetsAt":"2026-10-12T00:00:00.000Z"},"monthly":{"status":"ok","percent":19,"resetsAt":"2026-10-22T18:11:46.000Z"}}}`,
			want:    []QuotaBucket{{Window: "5h", Remaining: 0.02}, {Window: "weekly", Remaining: 0.61}, {Window: "monthly", Remaining: 0.81}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doer := quotaDoer(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != tc.wantURL || req.Header.Get("Authorization") != "Bearer k-"+tc.name {
					t.Errorf("request = %s %q", req.URL, req.Header.Get("Authorization"))
				}
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			backend := newAPIBackend(tc.name, spec.Provider{BaseURL: tc.baseURL}, spec.ModelConfig{}, BackendPolicy{}, t.TempDir(), quotaSecrets{"provider/" + tc.name: "k-" + tc.name}, doer, nil)
			groups, err := backend.Quota(context.Background())
			if err != nil || len(groups) != 1 {
				t.Fatalf("groups = %+v, err = %v", groups, err)
			}
			got := groups[0].Buckets
			if len(got) != len(tc.want) {
				t.Fatalf("buckets = %+v", got)
			}
			for i, want := range tc.want {
				if got[i].Window != want.Window || math.Abs(got[i].Remaining-want.Remaining) > 1e-9 || got[i].Reset.IsZero() {
					t.Errorf("bucket %d = %+v, want %+v", i, got[i], want)
				}
			}
		})
	}
	other := newAPIBackend("zai", spec.Provider{BaseURL: "https://api.z.ai/v1"}, spec.ModelConfig{}, BackendPolicy{}, t.TempDir(), nil, quotaDoer(func(*http.Request) (*http.Response, error) {
		t.Fatal("a provider without a plan endpoint must not be called")
		return nil, nil
	}), nil)
	if groups, err := other.Quota(context.Background()); err != nil || groups != nil {
		t.Fatalf("other provider = %+v, %v", groups, err)
	}
}

func TestWhatASessionHandsItsModelPassesTheGate(t *testing.T) {
	runtime := &Runtime{sessions: map[string]*Session{}}
	dir := t.TempDir()
	runtime.sessions["s1"] = &Session{rt: runtime, id: "s1", cwd: dir}
	runtime.SetGate(modelio.NewGate(modelio.Func(func(_ context.Context, in modelio.Input) string {
		return strings.ReplaceAll(in.Text, "s3cret", "hidden")
	})))
	path := filepath.Join(dir, "a.env")
	if err := os.WriteFile(path, []byte("KEY=s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := runtime.readTextFile(t.Context(), acp.ReadTextFileParams{SessionID: "s1", Path: path})
	if err != nil || file.Content != "KEY=hidden" {
		t.Errorf("file = %q, %v", file.Content, err)
	}
	runtime.SetSteeringSource(func(string) []string { return []string{"use s3cret"} })
	steering, err := runtime.handleSteering(t.Context(), acp.TakeSteeringParams{SessionID: "s1"})
	if err != nil || steering.Messages[0] != "use hidden" {
		t.Errorf("steering = %q, %v", steering.Messages, err)
	}
	blocks := []acp.ContentBlock{acp.TextBlock("log in with s3cret")}
	if got := runtime.gateBlocks(t.Context(), "", blocks); got[0].Text != "log in with hidden" || blocks[0].Text != "log in with s3cret" {
		t.Errorf("prompt = %q; the caller's blocks = %q", got[0].Text, blocks[0].Text)
	}
}

func TestAgyPrepareRuntimeRefusesAnotherHeldAccount(t *testing.T) {
	dir := t.TempDir()
	for _, slug := range []string{"a", "b"} {
		path := AgyAccountTokenPath(dir, slug)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"token":{"access_token":"`+slug+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backend := newAntigravityBackend("antigravity", spec.Provider{}, spec.ModelConfig{}, BackendPolicy{}, dir, "", nil)
	env := RuntimeEnv{
		RunID:     "run-a",
		AgentDir:  dir,
		Home:      t.TempDir(),
		Account:   "a",
		AgentSpec: AgyAgentSpec{Name: AgyAgentName, Description: "test agent", Server: "workflow"},
	}
	first, err := backend.PrepareRuntime(context.Background(), env)
	if err != nil {
		t.Fatalf("PrepareRuntime for a err = %v", err)
	}
	defer first.Cleanup()
	base, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	guard := agyGuardFor(base)
	guard.mu.Lock()
	before := guard.active
	guard.mu.Unlock()
	if before != 1 {
		t.Fatalf("held count = %d, want 1 for a", before)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env.RunID = "run-b"
	env.Home = t.TempDir()
	env.Account = "b"
	_, err = backend.PrepareRuntime(ctx, env)
	var inUse *AgyAccountInUseError
	if !errors.As(err, &inUse) {
		t.Fatalf("PrepareRuntime for b err = %v, want an AgyAccountInUseError", err)
	}
	if inUse.Held != "a" || inUse.Requested != "b" {
		t.Fatalf("in use error = %+v, want held a and requested b", inUse)
	}
	guard.mu.Lock()
	after := guard.active
	guard.mu.Unlock()
	if after != before {
		t.Fatalf("held count after refused b = %d, want %d unchanged", after, before)
	}
}

type rateLimitedCompleter struct{}

func (rateLimitedCompleter) Complete(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
}

type twoAccountSource struct{}

func (twoAccountSource) APIKey(context.Context, string) (string, error) { return "key-default", nil }

func (twoAccountSource) Accounts(string) ([]string, error) { return []string{"default", "work"}, nil }

func (twoAccountSource) Credential(_ context.Context, _, account string) (llm.Credential, error) {
	return llm.Credential{Key: "key-" + account, Account: account}, nil
}

func TestCompleteWithFailoverReportsAccountsExhaustedPerAccount(t *testing.T) {
	s := &session{id: "session-1", logger: slog.New(slog.DiscardHandler)}
	_, _, err := s.completeWithFailover(t.Context(), APIOptions{Client: rateLimitedCompleter{}, Accounts: twoAccountSource{}}, nil, nil, "", "openai/gpt-5", contextSize(nil, "openai/gpt-5"))
	var exhausted *failover.ExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("err = %v, want *failover.ExhaustedError", err)
	}
	if len(exhausted.Attempts) != 1 || exhausted.Attempts[0].Model != "openai/gpt-5" {
		t.Fatalf("attempts = %+v, want one attempt for openai/gpt-5", exhausted.Attempts)
	}
	for _, want := range []string{"default rate limited", "work rate limited"} {
		if !strings.Contains(exhausted.Attempts[0].Reason, want) {
			t.Fatalf("attempt reason = %q, want it to carry %q", exhausted.Attempts[0].Reason, want)
		}
	}
}

// BenchmarkMessageChunk is what one streamed token costs the agent's
// runtime: the update decoded, the reply kept and the event published to a
// subscriber.
func BenchmarkMessageChunk(b *testing.B) {
	rt, session := newBenchRuntime(b)
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	var update acp.SessionUpdate
	if err := json.Unmarshal([]byte(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"a token "}}`), &update); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		session.applyUpdate(update)
		<-sub.Events()
	}
}
