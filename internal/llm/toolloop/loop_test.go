package toolloop_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type recorder[T any] struct {
	mu       sync.Mutex
	requests []T
}

func newScript[T any](t *testing.T, reply func(index int, request T) string) (*recorder[T], *httptest.Server) {
	t.Helper()
	rec := &recorder[T]{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var request T
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode body: %v", err)
			return
		}
		rec.mu.Lock()
		index := len(rec.requests)
		rec.requests = append(rec.requests, request)
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, reply(index, request)); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return rec, srv
}

func (r *recorder[T]) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func (r *recorder[T]) request(index int) T {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[index]
}

type wireFunction struct {
	Name string `json:"name"`
}

type wireTool struct {
	Type     string          `json:"type"`
	Function json.RawMessage `json:"function"`
}

type wireToolChoice struct {
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireCall struct {
	ID string `json:"id"`
}

type wireMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCallID string     `json:"tool_call_id"`
	ToolCalls  []wireCall `json:"tool_calls"`
}

type wireRequest struct {
	Tools      []wireTool      `json:"tools"`
	ToolChoice json.RawMessage `json:"tool_choice"`
	Messages   []wireMessage   `json:"messages"`
}

func (r wireRequest) autoChoice() bool {
	return string(r.ToolChoice) == `"auto"`
}

func (r wireRequest) forcedTool() string {
	var choice wireToolChoice
	if err := json.Unmarshal(r.ToolChoice, &choice); err != nil || choice.Type != "function" {
		return ""
	}
	return choice.Function.Name
}

func (r wireRequest) toolNames(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, tool := range r.Tools {
		var function wireFunction
		if err := json.Unmarshal(tool.Function, &function); err != nil {
			t.Fatalf("decode tool %s: %v", tool.Type, err)
		}
		out[function.Name] = true
	}
	return out
}

func (r wireRequest) toolResults() []string {
	var out []string
	for _, message := range r.Messages {
		if message.Role == "tool" {
			out = append(out, message.Content)
		}
	}
	return out
}

func toolReply(id, name, arguments string) string {
	return fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, id, name, arguments)
}

func textReply(text string) string {
	encoded, err := json.Marshal(text)
	if err != nil {
		return `{"choices":[]}`
	}
	return fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, encoded)
}

func submitReply(markdown, outcome string) string {
	args, err := json.Marshal(map[string]string{"markdown": markdown, "outcome": outcome})
	if err != nil {
		return `{"choices":[]}`
	}
	return toolReply("submit", toolloop.SubmitToolName, string(args))
}

func discoverMarkdown() string {
	return "## Findings\nThe cache is cold.\n\n## Paths\ninternal/cache.go\n"
}

func executeMarkdown() string {
	return "## Changes\nAdded the cache.\n\n## Checks\ngo test ./...\n\n## Deviations\nNone.\n\n## Remaining risks\nNone.\n"
}

func testLoop(t *testing.T, url, workspace string, stage spec.StageID, mutate func(*toolloop.Loop)) *toolloop.Loop {
	t.Helper()
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: url, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
		Keys:      testkit.Keys{"test": testkit.TestKey},
	}
	loop := &toolloop.Loop{
		Client:       client,
		Model:        spec.ModelRef{Provider: "test", ID: "test-model"},
		Stage:        stage,
		SystemPrompt: prompt.Content("You are a worker."),
		Prompt:       "Do the stage.",
		Workspace:    workspace,
		MaxTurns:     8,
	}
	if mutate != nil {
		mutate(loop)
	}
	return loop
}

func TestLoopRejectsPathsOutsideTheWorkspace(t *testing.T) {
	workspace := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(workspace, "link.txt")
	if err := os.Symlink(outside, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		switch index {
		case 0:
			return toolReply("escape", toolloop.ReadFileToolName, `{"path":"../secret.txt"}`)
		case 1:
			return toolReply("link", toolloop.ReadFileToolName, `{"path":"link.txt"}`)
		default:
			return submitReply(discoverMarkdown(), "advance")
		}
	})
	if _, err := testLoop(t, hts.URL, workspace, spec.StageDiscover, nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(2).toolResults()
	if len(results) != 2 {
		t.Fatalf("tool results = %v", results)
	}
	for _, result := range results {
		if !strings.Contains(result, toolloop.ErrPathEscape.Error()) {
			t.Fatalf("tool result = %q, want a path denial", result)
		}
	}
}

func TestLoopReturnsGateDenialsToTheModel(t *testing.T) {
	workspace := t.TempDir()
	var gated []string
	gate := func(_ context.Context, call llm.ToolCall) error {
		gated = append(gated, call.Name)
		return errors.New("writes are refused outside execute")
	}
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("write", toolloop.WriteToolName, `{"path":"notes.txt","content":"x"}`)
		}
		return submitReply(executeMarkdown(), "done")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageExecute, func(l *toolloop.Loop) { l.Gate = gate })
	output, err := loop.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Outcome != spec.OutcomeDone {
		t.Fatalf("output = %+v", output)
	}
	if len(gated) != 1 || gated[0] != toolloop.WriteToolName {
		t.Fatalf("gated calls = %v", gated)
	}
	if _, err := os.Stat(filepath.Join(workspace, "notes.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the gate did not stop the write: %v", err)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], "writes are refused") {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopKillsTheProcessGroupOnTimeout(t *testing.T) {
	workspace := t.TempDir()
	pid := 0
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("sleep", toolloop.BashToolName, `{"command":"sleep 30 & echo $!; wait","timeoutMs":300}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	if _, err := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) {
		l.Gate = toolloop.AllowAll
		l.ShellGuard = guard.Off
	}).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	result := srv.request(1).toolResults()
	if len(result) != 1 || !strings.Contains(result[0], "command killed: timeout") {
		t.Fatalf("bash result = %v", result)
	}
	for field := range strings.FieldsSeq(result[0]) {
		value, err := strconv.Atoi(field)
		if err == nil && value > 1 {
			pid = value
			break
		}
	}
	if pid == 0 {
		t.Fatalf("the bash result holds no pid: %v", result)
	}
	if !processStopped(t, pid) {
		t.Fatalf("the background child %d still runs after the timeout", pid)
	}
}

func processStopped(t *testing.T, pid int) bool {
	t.Helper()
	path := fmt.Sprintf("/proc/%d/stat", pid)
	for range 100 {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err != nil {
			return false
		}
		fields := strings.Fields(string(data))
		if len(fields) >= 3 {
			state := fields[2]
			if state == "Z" || state == "X" || state == "x" {
				return true
			}
		}
		timer := time.NewTimer(20 * time.Millisecond)
		<-timer.C
	}
	return false
}

func TestLoopTruncatesToolOutput(t *testing.T) {
	workspace := t.TempDir()
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("big", toolloop.BashToolName, `{"command":"head -c 200000 /dev/zero | tr '\\0' x"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	if _, err := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) { l.Gate = toolloop.AllowAll }).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 {
		t.Fatalf("tool results = %d", len(results))
	}
	if len(results[0]) > toolloop.MaxToolTextBytes {
		t.Fatalf("tool result is %d bytes, want at most %d", len(results[0]), toolloop.MaxToolTextBytes)
	}
	if !strings.Contains(results[0], "bytes cut here. The whole text, ") {
		t.Fatalf("the result does not say where its whole output is: %q", results[0][:200])
	}
}

func TestLoopCapsAggregateToolOutputInOneTurn(t *testing.T) {
	small := "small sibling"
	large := strings.Repeat("x", toolloop.MaxToolTextBytes)
	tool := func(name, text string) toolloop.Tool {
		return toolloop.Tool{
			ToolSpec: llm.ToolSpec{Name: name, Parameters: json.RawMessage(`{"type":"object"}`)},
			Parallel: true,
			Run: func(context.Context, json.RawMessage) (string, error) {
				return text, nil
			},
		}
	}
	largeCalls := toolloop.MaxTurnToolBytes/toolloop.MaxToolTextBytes + 2
	calls := make([][2]string, 0, largeCalls+1)
	for range largeCalls {
		calls = append(calls, [2]string{"large", `{}`})
	}
	calls = append(calls, [2]string{"small", `{}`})
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolsReply(calls...)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.Tools = []toolloop.Tool{tool("large", large), tool("small", small)}
		l.Builtins = []string{}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != len(calls) {
		t.Fatalf("tool results = %d, want %d", len(results), len(calls))
	}
	total := 0
	for _, result := range results {
		total += len(result)
	}
	if total > toolloop.MaxTurnToolBytes {
		t.Fatalf("turn tool output is %d bytes, want at most %d", total, toolloop.MaxTurnToolBytes)
	}
	if results[len(results)-1] != small {
		t.Fatalf("small sibling result = %q, want %q untouched", results[len(results)-1], small)
	}
}

func TestLoopEmitsToolResultBeforeReviewOfTheSameTurn(t *testing.T) {
	var events []toolloop.LoopEvent
	args, err := json.Marshal(map[string]string{"markdown": discoverMarkdown(), "outcome": "advance"})
	if err != nil {
		t.Fatal(err)
	}
	tool := toolloop.Tool{
		ToolSpec: llm.ToolSpec{Name: "note", Parameters: json.RawMessage(`{"type":"object"}`)},
		Run: func(context.Context, json.RawMessage) (string, error) {
			return "noted", nil
		},
	}
	_, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolsReply([2]string{"note", `{}`}, [2]string{toolloop.SubmitToolName, string(args)})
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	rec := &testkit.MetricsRecorder{}
	seen := false
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.Tools = []toolloop.Tool{tool}
		l.Builtins = []string{}
		l.Metrics = rec
		l.OnEvent = func(event toolloop.LoopEvent) {
			events = append(events, event)
		}
		l.Review = func(spec.StageOutput) error {
			seen = slices.ContainsFunc(events, func(event toolloop.LoopEvent) bool {
				return event.Kind == toolloop.LoopToolResult && event.Name == "note"
			})
			return nil
		}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Fatalf("events before Review = %+v, want the note result already emitted", events)
	}
	if !slices.ContainsFunc(rec.ToolRecords(), func(record metrics.ToolRecord) bool { return record.Name == "note" }) {
		t.Fatalf("tool records = %+v, want the note call recorded", rec.ToolRecords())
	}
}

func TestLoopEmitsEachToolResultBeforeTheNextCallStarts(t *testing.T) {
	var events []toolloop.LoopEvent
	tool := toolloop.Tool{
		ToolSpec: llm.ToolSpec{Name: "note", Parameters: json.RawMessage(`{"type":"object"}`)},
		Run: func(context.Context, json.RawMessage) (string, error) {
			return "noted", nil
		},
	}
	_, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolsReply([2]string{"note", `{}`}, [2]string{"note", `{}`})
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.Tools = []toolloop.Tool{tool}
		l.Builtins = []string{}
		l.OnEvent = func(event toolloop.LoopEvent) {
			events = append(events, event)
		}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, event := range events {
		kinds = append(kinds, event.Kind+" "+event.Name)
	}
	want := []string{"tool note", "result note", "tool note", "result note"}
	if !slices.Equal(kinds, want) {
		t.Fatalf("events = %v, want %v", kinds, want)
	}
}

func TestLoopClippedTurnResultsKeepTheOriginalSpillFile(t *testing.T) {
	spill.Use(spill.Dir(t.TempDir()))
	large := strings.Repeat("x", 40<<10)
	tool := toolloop.Tool{
		ToolSpec: llm.ToolSpec{Name: "large", Parameters: json.RawMessage(`{"type":"object"}`)},
		Parallel: true,
		Run: func(context.Context, json.RawMessage) (string, error) {
			return large, nil
		},
	}
	calls := [][2]string{{"large", `{}`}, {"large", `{}`}, {"large", `{}`}}
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolsReply(calls...)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.Tools = []toolloop.Tool{tool}
		l.Builtins = []string{}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != len(calls) {
		t.Fatalf("tool results = %d, want %d", len(results), len(calls))
	}
	total := 0
	marker := fmt.Sprintf("The whole text, %d bytes, is saved at `", len(large))
	for i, result := range results {
		total += len(result)
		_, rest, ok := strings.Cut(result, marker)
		if !ok {
			t.Fatalf("result %d does not name its %d byte original: %q", i, len(large), result[:200])
		}
		path, _, ok := strings.Cut(rest, "`")
		if !ok {
			t.Fatalf("result %d does not name the spill file: %q", i, result[:200])
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != large {
			t.Fatalf("spill file %s holds %d bytes, want the %d byte original", path, len(data), len(large))
		}
	}
	if total > toolloop.MaxTurnToolBytes {
		t.Fatalf("turn tool output is %d bytes, want at most %d", total, toolloop.MaxTurnToolBytes)
	}
}

func TestLoopKeepsTurnResultsAtTheAggregateCap(t *testing.T) {
	text := strings.Repeat("x", toolloop.MaxToolTextBytes)
	if 2*len(text) != toolloop.MaxTurnToolBytes {
		t.Fatalf("setup: two results are %d bytes, want the %d byte cap", 2*len(text), toolloop.MaxTurnToolBytes)
	}
	tool := toolloop.Tool{
		ToolSpec: llm.ToolSpec{Name: "large", Parameters: json.RawMessage(`{"type":"object"}`)},
		Parallel: true,
		Run: func(context.Context, json.RawMessage) (string, error) {
			return text, nil
		},
	}
	calls := [][2]string{{"large", `{}`}, {"large", `{}`}}
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolsReply(calls...)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.Tools = []toolloop.Tool{tool}
		l.Builtins = []string{}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != len(calls) {
		t.Fatalf("tool results = %d, want %d", len(results), len(calls))
	}
	for i, result := range results {
		if result != text {
			t.Fatalf("result %d is %d bytes, want the %d bytes unchanged", i, len(result), len(text))
		}
	}
}

func TestLoopCapsAggregateToolOutputKeepsLargeResultsUseful(t *testing.T) {
	large := strings.Repeat("x", toolloop.MaxToolTextBytes-1)
	tool := toolloop.Tool{
		ToolSpec: llm.ToolSpec{Name: "large", Parameters: json.RawMessage(`{"type":"object"}`)},
		Parallel: true,
		Run: func(context.Context, json.RawMessage) (string, error) {
			return large, nil
		},
	}
	calls := [][2]string{{"large", `{}`}, {"large", `{}`}, {"large", `{}`}}
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolsReply(calls...)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.Tools = []toolloop.Tool{tool}
		l.Builtins = []string{}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != len(calls) {
		t.Fatalf("tool results = %d, want %d", len(results), len(calls))
	}
	total := 0
	for _, result := range results {
		total += len(result)
	}
	if total > toolloop.MaxTurnToolBytes {
		t.Fatalf("turn tool output is %d bytes, want at most %d", total, toolloop.MaxTurnToolBytes)
	}
	for i, result := range results {
		if len(result) < toolloop.MaxToolTextBytes/4 {
			t.Fatalf("large result %d is %d bytes, want at least %d", i, len(result), toolloop.MaxToolTextBytes/4)
		}
	}
}

// requestMessages decodes the wire message list of one recorded request.
func requestMessages(t *testing.T, request map[string]any) []map[string]any {
	t.Helper()
	raw, ok := request["messages"].([]any)
	if !ok {
		t.Fatalf("messages = %v", request["messages"])
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		message, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("message = %v", item)
		}
		out = append(out, message)
	}
	return out
}

// messageText returns the text of one wire message, whether the compaction
// markers turned it into a content-part list or it stayed a plain string.
func messageText(message map[string]any) string {
	switch content := message["content"].(type) {
	case string:
		return content
	case []any:
		var text strings.Builder
		for _, part := range content {
			item, _ := part.(map[string]any)
			if value, ok := item["text"].(string); ok {
				text.WriteString(value)
			}
		}
		return text.String()
	}
	return ""
}

func TestLoopCompactsHistoryUnderThePromptBudget(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "big.txt"), []byte(strings.Repeat("a", 8<<10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const turns = 6
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index < turns {
			return toolReply(fmt.Sprintf("read-%d", index), toolloop.ReadFileToolName, `{"path":"big.txt"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) {
		l.MaxTurns = turns
		l.PromptByteBudget = 5 << 10
		// The cache key only reaches the wire on a provider that documents it.
		l.Client.Providers["test"] = spec.Provider{
			BaseURL: hts.URL,
			Tools:   spec.BoolPtr(true),
			Compat:  &spec.ProviderCompat{SupportsPromptCacheKey: spec.BoolPtr(true)},
		}
	})
	output, err := loop.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Markdown != discoverMarkdown() {
		t.Fatalf("output = %+v", output)
	}
	if got := srv.count(); got != turns+1 {
		t.Fatalf("requests = %d, want %d", got, turns+1)
	}

	// Compaction keeps the system prompt and the task byte-identical, so the
	// key that routes the run to its cache must not move when it happens.
	key, _ := srv.request(0)["prompt_cache_key"].(string)
	if key == "" {
		t.Fatalf("first request carries no prompt_cache_key: %+v", srv.request(0))
	}
	for index := range turns + 1 {
		if got, _ := srv.request(index)["prompt_cache_key"].(string); got != key {
			t.Fatalf("request %d cache key = %q, want %q for the whole run", index, got, key)
		}
	}

	last := requestMessages(t, srv.request(turns))
	if len(last) < 2 {
		t.Fatalf("last request messages = %+v", last)
	}
	if last[0]["role"] != "system" || messageText(last[0]) != "You are a worker." {
		t.Fatalf("first message = %+v, want the retained system prompt", last[0])
	}
	if last[1]["role"] != "user" || messageText(last[1]) != "Do the stage." {
		t.Fatalf("second message = %+v, want the retained initial task", last[1])
	}
	minted := map[string]bool{}
	tools, placeholder := 0, false
	for i, message := range last {
		if message["role"] == "tool" {
			tools++
			id, _ := message["tool_call_id"].(string)
			if id == "" || !minted[id] {
				t.Fatalf("message %d is an orphaned tool result: %+v", i, message)
			}
			if messageText(message) == "[earlier tool output compacted]" {
				placeholder = true
			}
			continue
		}
		calls, _ := message["tool_calls"].([]any)
		for _, item := range calls {
			call, _ := item.(map[string]any)
			id, _ := call["id"].(string)
			minted[id] = true
		}
	}
	if tools == 0 {
		t.Fatalf("last request holds no tool result: %+v", last)
	}
	if tools >= turns && !placeholder {
		t.Fatalf("no compaction happened: the last request holds every tool result unclipped: %d results, %+v", tools, last)
	}
}

func TestLoopRejectsUnknownStages(t *testing.T) {
	_, hts := newScript(t, func(int, wireRequest) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageID("nonsense"), nil)
	if _, err := loop.Run(context.Background()); !errors.Is(err, toolloop.ErrUnknownStage) {
		t.Fatalf("err = %v, want ErrUnknownStage", err)
	}
}

func TestLoopMissingWorkspace(t *testing.T) {
	_, hts := newScript(t, func(int, wireRequest) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, filepath.Join(t.TempDir(), "missing"), spec.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err == nil {
		t.Fatal("Run accepted a missing workspace")
	}
}

func TestLoopFailsClosedWithoutAGate(t *testing.T) {
	workspace := t.TempDir()
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("write", toolloop.WriteToolName, `{"path":"notes.txt","content":"x"}`)
		}
		return submitReply(executeMarkdown(), "done")
	})
	if _, err := testLoop(t, hts.URL, workspace, spec.StageExecute, nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "notes.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a gated tool ran without a gate: %v", err)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], toolloop.ErrToolNotPermitted.Error()) {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopBuiltinsAllowlist(t *testing.T) {
	workspace := t.TempDir()
	srv, hts := newScript(t, func(int, wireRequest) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) {
		l.Builtins = []string{toolloop.ReadFileToolName, toolloop.GrepSearchToolName}
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	names := srv.request(0).toolNames(t)
	for _, want := range []string{toolloop.ReadFileToolName, toolloop.GrepSearchToolName, toolloop.SubmitToolName} {
		if !names[want] {
			t.Fatalf("tool %q is missing from %v", want, names)
		}
	}
	for _, unwanted := range []string{toolloop.WriteToolName, toolloop.EditFileToolName, toolloop.BashToolName, toolloop.ListToolName, toolloop.GlobFilesToolName} {
		if names[unwanted] {
			t.Fatalf("tool %q is present in %v", unwanted, names)
		}
	}
}

func TestLoopRejectsUnknownBuiltins(t *testing.T) {
	_, hts := newScript(t, func(int, wireRequest) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.Builtins = []string{"nonsense"}
	})
	if _, err := loop.Run(context.Background()); !errors.Is(err, toolloop.ErrUnknownBuiltin) {
		t.Fatalf("err = %v, want ErrUnknownBuiltin", err)
	}
}

func sameTools(first, second wireRequest) bool {
	return slices.EqualFunc(first.Tools, second.Tools, func(a, b wireTool) bool {
		return a.Type == b.Type && bytes.Equal(a.Function, b.Function)
	})
}

func TestLoopRecordsCompactionSavingsUnderThePromptBudget(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "big.txt"), []byte(strings.Repeat("a", 8<<10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const turns = 6
	_, hts := newScript(t, func(index int, _ wireRequest) string {
		if index < turns {
			return toolReply(fmt.Sprintf("read-%d", index), toolloop.ReadFileToolName, `{"path":"big.txt"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	rec := &testkit.MetricsRecorder{}
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) {
		l.MaxTurns = turns
		l.PromptByteBudget = 5 << 10
		l.Metrics = rec
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	compactions := rec.CompactionRecords()
	if len(compactions) == 0 {
		t.Fatal("compactions = 0, want at least one loop_budget record once the prompt crossed the budget")
	}
	record := compactions[0]
	if record.Trigger != "loop_budget" {
		t.Fatalf("trigger = %q, want loop_budget", record.Trigger)
	}
	if record.TokensBefore <= record.TokensAfter || record.TokensSaved != record.TokensBefore-record.TokensAfter || record.TokensSaved <= 0 {
		t.Fatalf("compaction = %+v, want tokens saved as the before-minus-after difference", record)
	}
	if record.MessagesAfter > record.MessagesBefore || record.MessagesBefore == 0 {
		t.Fatalf("compaction = %+v, want the compacted message count no larger than before", record)
	}
}

func TestLoopRecordsToolCallStatuses(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, hts := newScript(t, func(index int, _ wireRequest) string {
		switch index {
		case 0:
			return toolReply("read", toolloop.ReadFileToolName, `{"path":"a.txt"}`)
		case 1:
			return toolReply("unknown", "nope", `{}`)
		case 2:
			return toolReply("guard", toolloop.BashToolName, `{"command":"cat a.txt"}`)
		case 3:
			return toolReply("write", toolloop.WriteToolName, `{"path":"b.txt","content":"x"}`)
		default:
			return submitReply(executeMarkdown(), "done")
		}
	})
	rec := &testkit.MetricsRecorder{}
	loop := testLoop(t, hts.URL, workspace, spec.StageExecute, func(l *toolloop.Loop) {
		l.ShellGuard = guard.Strict
		l.Gate = func(_ context.Context, call llm.ToolCall) error {
			if call.Name == toolloop.WriteToolName {
				return errors.New("writes refused")
			}
			return nil
		}
		l.Metrics = rec
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, record := range rec.ToolRecords() {
		statuses[record.Name] = record.Status
	}
	for name, want := range map[string]string{
		toolloop.ReadFileToolName: "ok",
		"nope":                    "error",
		toolloop.BashToolName:     "denied",
		toolloop.WriteToolName:    "denied",
		toolloop.SubmitToolName:   "ok",
	} {
		if got := statuses[name]; got != want {
			t.Fatalf("tool %q status = %q, want %q (all records: %+v)", name, got, want, rec.ToolRecords())
		}
	}
}

func TestLoopToolMetricsKeepCallerScopeAndDoNotRecordAPICalls(t *testing.T) {
	workspace := t.TempDir()
	srv, hts := newScript(t, func(int, wireRequest) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	rec := &testkit.MetricsRecorder{}
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) { l.Metrics = rec })
	ctx := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1", SessionID: "sess-1", Role: "scout"})
	if _, err := loop.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	if calls := rec.CallRecords(); len(calls) != 0 {
		t.Fatalf("loop emitted %d RecordCall, want none: the client is the sole emitter", len(calls))
	}
	tools := rec.ToolRecords()
	if len(tools) == 0 {
		t.Fatal("tool records = 0, want the submission call recorded")
	}
	scopes := rec.ScopeRecords()
	want := metrics.CallScope{RunID: "run-1", SessionID: "sess-1", Role: "scout", Stage: string(spec.StageDiscover), Operation: "worker_loop"}
	for _, scope := range scopes {
		if scope != want {
			t.Fatalf("scope = %+v, want %+v", scope, want)
		}
	}
}

func TestLoopWarnsBeforeTheLimitAndRetriesForcedSubmissions(t *testing.T) {
	const turns = 10
	srv, hts := newScript(t, func(index int, request map[string]any) string {
		switch {
		case request["tool_choice"] == "auto":
			return testkit.LLMToolCall(fmt.Sprintf("call_%d", index), toolloop.ListToolName, `{"path":"."}`)
		case index == turns:
			return submitReply("no headings at all", "advance")
		default:
			return submitReply(discoverMarkdown(), "advance")
		}
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) { l.MaxTurns = turns })
	output, err := loop.Run(context.Background())
	if err != nil || output.Outcome != spec.OutcomeAdvance {
		t.Fatalf("output = %+v, err = %v; want the retried submission accepted", output, err)
	}
	if srv.count() != turns+2 {
		t.Fatalf("requests = %d, want %d turns and two forced submissions", srv.count(), turns+2)
	}
	warned := func(index int) bool {
		body, _ := json.Marshal(srv.request(index)["messages"])
		return strings.Contains(string(body), "Turn budget: 5 turns left")
	}
	if warned(4) || !warned(5) {
		t.Fatalf("the wrap-up notice should first appear on turn 5 of %d", turns)
	}
}

func TestAWorkerOutOfTimeSubmitsWhatItHasBeforeTheDeadline(t *testing.T) {
	srv, hts := newScript(t, func(index int, request map[string]any) string {
		if request["tool_choice"] == "auto" {
			time.Sleep(40 * time.Millisecond)
			return testkit.LLMToolCall(fmt.Sprintf("call_%d", index), toolloop.ListToolName, `{"path":"."}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.MaxTurns = 1000
		l.Deadline = 600 * time.Millisecond
	})
	output, err := loop.Run(context.Background())
	if err != nil || output.Outcome != spec.OutcomeAdvance {
		t.Fatalf("output = %+v, err = %v; want the findings submitted before the deadline", output, err)
	}
	last, _ := json.Marshal(srv.request(srv.count() - 2)["messages"])
	if !strings.Contains(string(last), "Time budget:") {
		t.Fatal("the worker was not told its time was nearly spent")
	}
}

func TestFinalSubmissionRefusesOtherToolsAndValidatesJSON(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		switch index {
		case 0:
			return toolReply("read", toolloop.ListToolName, `{"path":"."}`)
		case 1:
			return toolReply("read-again", toolloop.ListToolName, `{"path":"."}`)
		case 2:
			return textReply(`{"markdown":"missing headings","outcome":"done"}`)
		default:
			return textReply(`{"markdown":"## Changes\nFinished.\n\n## Checks\nRan tests.","outcome":"done"}`)
		}
	})
	reviews := 0
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageImplement, func(l *toolloop.Loop) {
		l.MaxTurns = 1
		l.Review = func(spec.StageOutput) error { reviews++; return nil }
	})
	out, err := loop.Run(t.Context())
	if err != nil || out.Outcome != spec.OutcomeDone || reviews != 1 || srv.count() != 4 {
		t.Fatalf("output=%+v reviews=%d requests=%d error=%v", out, reviews, srv.count(), err)
	}
	for _, i := range []int{1, 2, 3} {
		if !sameTools(srv.request(0), srv.request(i)) {
			t.Fatalf("wrap-up tools on request %d = %v, want the same list as the loop %v", i, srv.request(i).Tools, srv.request(0).Tools)
		}
		names := srv.request(i).toolNames(t)
		if !names[toolloop.ListToolName] || !names[toolloop.SubmitToolName] {
			t.Fatalf("wrap-up tools = %v, want every loop tool offered", names)
		}
	}
	results := srv.request(2).toolResults()
	if len(results) == 0 || !strings.Contains(results[len(results)-1], toolloop.ErrToolNotPermitted.Error()) {
		t.Fatalf("wrap-up tool results = %v, want the other tool refused", results)
	}
}

func TestImplementerPreservesPartialReportAtTurnLimit(t *testing.T) {
	_, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("read", toolloop.ListToolName, `{"path":"."}`)
		}
		return submitReply("## Changes\nPartial.\n\n## Checks\nStill pending.", "blocked")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageImplement, func(l *toolloop.Loop) { l.MaxTurns = 1 })
	out, err := loop.Run(t.Context())
	if !errors.Is(err, toolloop.ErrMaxTurns) || !strings.Contains(out.Markdown, "Still pending") {
		t.Fatalf("output=%+v error=%v", out, err)
	}
}

// A worker with no turns left cannot run the check its review asks for, so its
// report is kept and says so.
func TestAReviewDoesNotLoseTheReportOfAWorkerOutOfTurns(t *testing.T) {
	_, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("read", toolloop.ListToolName, `{"path":"."}`)
		}
		return submitReply("## Changes\nFinished.\n\n## Checks\nRan tests.", "done")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageImplement, func(l *toolloop.Loop) {
		l.MaxTurns = 1
		l.Review = func(spec.StageOutput) error { return errors.New("run project_check first") }
	})
	out, err := loop.Run(t.Context())
	if err != nil || !strings.Contains(out.Markdown, "Finished.") || !strings.Contains(out.Markdown, "NOT VERIFIED") || !strings.Contains(out.Markdown, "run project_check first") {
		t.Fatalf("output=%+v error=%v", out, err)
	}
}

func TestAMissingPathSaysWhatIsThere(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, "web", "auth"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "web", "login.go"), []byte("package web\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tools, err := toolloop.WorkspaceTools(workspace)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		args := ""
		switch tool.Name {
		case toolloop.ReadFileToolName, toolloop.ListToolName:
			args = `{"path":"web/session/login.go"}`
		case toolloop.EditFileToolName:
			args = `{"path":"web/session/login.go","old":"a","new":"b"}`
		default:
			continue
		}
		_, _, err := tool.Call(t.Context(), json.RawMessage(args))
		if err == nil || !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "exists is web, with: auth/, login.go") {
			t.Errorf("%s: %v", tool.Name, err)
		}
	}
	for _, tool := range tools {
		if tool.Name == toolloop.ReadFileToolName {
			if _, _, err := tool.Call(t.Context(), json.RawMessage(`{"path":"../elsewhere/x"}`)); err == nil || strings.Contains(err.Error(), "with:") {
				t.Errorf("a path outside: %v", err)
			}
		}
	}
}
