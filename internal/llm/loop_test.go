package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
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
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

type script struct {
	mu       sync.Mutex
	requests []map[string]any
	handler  func(index int, request map[string]any) string
}

func newScript(t *testing.T, handler func(index int, request map[string]any) string) (*script, *httptest.Server) {
	t.Helper()
	s := &script{handler: handler}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode body: %v", err)
		}
		s.mu.Lock()
		index := len(s.requests)
		s.requests = append(s.requests, request)
		s.mu.Unlock()
		reply := s.handler(index, request)
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, reply); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return s, srv
}

func (s *script) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *script) request(index int) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[index]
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
	return toolReply("submit", llm.SubmitToolName, string(args))
}

func discoverMarkdown() string {
	return "## Findings\nThe cache is cold.\n\n## Paths\ninternal/cache.go\n"
}

func executeMarkdown() string {
	return "## Changes\nAdded the cache.\n\n## Checks\ngo test ./...\n\n## Deviations\nNone.\n\n## Remaining risks\nNone.\n"
}

func testLoop(t *testing.T, url, workspace string, stage spec.StageID, mutate func(*llm.Loop)) *llm.Loop {
	t.Helper()
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: url, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
		Keys:      keys{"test": testKey},
	}
	loop := &llm.Loop{
		Client:       client,
		Model:        spec.ModelRef{Provider: "test", ID: "test-model"},
		Stage:        stage,
		SystemPrompt: "You are a worker.",
		Prompt:       "Do the stage.",
		Workspace:    workspace,
		MaxTurns:     8,
	}
	if mutate != nil {
		mutate(loop)
	}
	return loop
}

func toolMessages(t *testing.T, request map[string]any) []string {
	t.Helper()
	raw, ok := request["messages"].([]any)
	if !ok {
		t.Fatalf("messages = %v", request["messages"])
	}
	var out []string
	for _, item := range raw {
		message, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("message = %v", item)
		}
		if message["role"] == "tool" {
			content, _ := message["content"].(string)
			out = append(out, content)
		}
	}
	return out
}

func TestLoopSubmitsAnAcceptedOutput(t *testing.T) {
	srv, hts := newScript(t, func(int, map[string]any) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	workspace := t.TempDir()
	output, err := testLoop(t, hts.URL, workspace, spec.StageDiscover, nil).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Stage != spec.StageDiscover || output.Outcome != spec.OutcomeAdvance || output.Markdown != discoverMarkdown() {
		t.Fatalf("output = %+v", output)
	}
	if srv.count() != 1 {
		t.Fatalf("requests = %d, want 1", srv.count())
	}
	request := srv.request(0)
	tools, ok := request["tools"].([]any)
	if !ok || len(tools) == 0 {
		t.Fatalf("tools = %v", request["tools"])
	}
	var submit map[string]any
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		function, _ := tool["function"].(map[string]any)
		if function["name"] == llm.SubmitToolName {
			submit, _ = function["parameters"].(map[string]any)
		}
	}
	if submit == nil {
		t.Fatal("the submit_output tool is missing")
	}
	properties, _ := submit["properties"].(map[string]any)
	outcome, _ := properties["outcome"].(map[string]any)
	enum, _ := outcome["enum"].([]any)
	schema, ok := spec.LookupSchema(spec.StageDiscover)
	if !ok {
		t.Fatal("the discover schema is missing")
	}
	want := schema.OutcomeEnum()
	if len(enum) != len(want) {
		t.Fatalf("outcome enum = %v, want %v", enum, want)
	}
	for i, value := range enum {
		if value != want[i] {
			t.Fatalf("outcome enum = %v, want %v", enum, want)
		}
	}
}

func TestLoopStopsAtMaxTurns(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, hts := newScript(t, func(int, map[string]any) string {
		return toolReply("read", llm.ReadFileToolName, `{"path":"a.txt"}`)
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) { l.MaxTurns = 3 })
	_, err := loop.Run(context.Background())
	if !errors.Is(err, llm.ErrMaxTurns) {
		t.Fatalf("err = %v, want ErrMaxTurns", err)
	}
	if srv.count() != 4 {
		t.Fatalf("requests = %d, want 4", srv.count())
	}
}

func TestLoopForcesSubmissionWhenTurnsRunOut(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index < 3 {
			return toolReply("read", llm.ReadFileToolName, `{"path":"a.txt"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) { l.MaxTurns = 3 })
	output, err := loop.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Markdown != discoverMarkdown() || output.Outcome != spec.OutcomeAdvance {
		t.Fatalf("output = %+v", output)
	}
	if srv.count() != 4 {
		t.Fatalf("requests = %d, want 4", srv.count())
	}
	request := srv.request(3)
	last := lastMessage(t, request)
	content, _ := last["content"].(string)
	if last["role"] != "user" || !strings.Contains(content, llm.SubmitToolName) {
		t.Fatalf("the forced request holds no submission nudge: %v", request["messages"])
	}
	choice, _ := request["tool_choice"].(map[string]any)
	function, _ := choice["function"].(map[string]any)
	if choice["type"] != "function" || function["name"] != llm.SubmitToolName {
		t.Fatalf("tool_choice = %v", request["tool_choice"])
	}
}

func TestLoopIgnoresToolsAfterBudget(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, hts := newScript(t, func(int, map[string]any) string {
		return toolReply("read", llm.ReadFileToolName, `{"path":"a.txt"}`)
	})
	executed := 0
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) {
		l.MaxTurns = 3
		l.OnTool = func(string, string) { executed++ }
	})
	_, err := loop.Run(context.Background())
	if !errors.Is(err, llm.ErrMaxTurns) {
		t.Fatalf("err = %v, want ErrMaxTurns", err)
	}
	if srv.count() != 4 {
		t.Fatalf("requests = %d, want 4", srv.count())
	}
	if executed != 3 {
		t.Fatalf("tool executions = %d, want 3", executed)
	}
	choice, _ := srv.request(3)["tool_choice"].(map[string]any)
	function, _ := choice["function"].(map[string]any)
	if function["name"] != llm.SubmitToolName {
		t.Fatalf("tool_choice = %v", srv.request(3)["tool_choice"])
	}
}

func TestLoopNudgesForcedSubmission(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return textReply("The cache is cold.")
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	output, err := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Markdown != discoverMarkdown() {
		t.Fatalf("output = %+v", output)
	}
	if srv.count() != 2 {
		t.Fatalf("requests = %d, want 2", srv.count())
	}
	last := lastMessage(t, srv.request(1))
	content, _ := last["content"].(string)
	if last["role"] != "user" || !strings.Contains(content, llm.SubmitToolName) {
		t.Fatalf("the forced request holds no submission nudge: %v", srv.request(1)["messages"])
	}
}

func lastMessage(t *testing.T, request map[string]any) map[string]any {
	t.Helper()
	raw, ok := request["messages"].([]any)
	if !ok || len(raw) == 0 {
		t.Fatalf("messages = %v", request["messages"])
	}
	message, ok := raw[len(raw)-1].(map[string]any)
	if !ok {
		t.Fatalf("message = %v", raw[len(raw)-1])
	}
	return message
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
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		switch index {
		case 0:
			return toolReply("escape", llm.ReadFileToolName, `{"path":"../secret.txt"}`)
		case 1:
			return toolReply("link", llm.ReadFileToolName, `{"path":"link.txt"}`)
		default:
			return submitReply(discoverMarkdown(), "advance")
		}
	})
	if _, err := testLoop(t, hts.URL, workspace, spec.StageDiscover, nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(2))
	if len(results) != 2 {
		t.Fatalf("tool results = %v", results)
	}
	for _, result := range results {
		if !strings.Contains(result, llm.ErrPathEscape.Error()) {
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
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("write", llm.WriteToolName, `{"path":"notes.txt","content":"x"}`)
		}
		return submitReply(executeMarkdown(), "done")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageExecute, func(l *llm.Loop) { l.Gate = gate })
	output, err := loop.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Outcome != spec.OutcomeDone {
		t.Fatalf("output = %+v", output)
	}
	if len(gated) != 1 || gated[0] != llm.WriteToolName {
		t.Fatalf("gated calls = %v", gated)
	}
	if _, err := os.Stat(filepath.Join(workspace, "notes.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the gate did not stop the write: %v", err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], "writes are refused") {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopKillsTheProcessGroupOnTimeout(t *testing.T) {
	workspace := t.TempDir()
	pid := 0
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("sleep", llm.BashToolName, `{"command":"sleep 30 & echo $!; wait","timeoutMs":300}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	if _, err := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) { l.Gate = llm.AllowAll }).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	result := toolMessages(t, srv.request(1))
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
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("big", llm.BashToolName, `{"command":"head -c 200000 /dev/zero | tr '\\0' x"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	if _, err := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) { l.Gate = llm.AllowAll }).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 {
		t.Fatalf("tool results = %d", len(results))
	}
	if len(results[0]) > (64<<10)+128 {
		t.Fatalf("tool result is %d bytes, want at most 64 KiB", len(results[0]))
	}
	if !strings.Contains(results[0], "truncated") {
		t.Fatalf("the result holds no truncation marker")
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

// cacheGeneration reads the g<gen> suffix the loop appends to its cache key.
func cacheGeneration(t *testing.T, request map[string]any) int {
	t.Helper()
	key, _ := request["prompt_cache_key"].(string)
	index := strings.LastIndex(key, ":g")
	if index < 0 {
		return -1
	}
	gen, err := strconv.Atoi(key[index+2:])
	if err != nil {
		t.Fatalf("cache key %q carries no generation", key)
	}
	return gen
}

func TestLoopCompactsHistoryUnderThePromptBudget(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "big.txt"), []byte(strings.Repeat("a", 8<<10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const turns = 6
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index < turns {
			return toolReply(fmt.Sprintf("read-%d", index), llm.ReadFileToolName, `{"path":"big.txt"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) {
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

	// The first request has nothing to compact yet.
	if gen := cacheGeneration(t, srv.request(0)); gen != 0 {
		t.Fatalf("first cache generation = %d, want 0", gen)
	}
	compacted := false
	previous := 0
	for index := range turns + 1 {
		gen := cacheGeneration(t, srv.request(index))
		if gen < previous {
			t.Fatalf("request %d cache generation went backwards: %d after %d", index, gen, previous)
		}
		if gen > 0 {
			compacted = true
		}
		previous = gen
	}
	if !compacted {
		t.Fatal("the cache key never moved past g0, so no compaction happened")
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
		t.Fatalf("last request still holds every tool result unclipped: %d results, %+v", tools, last)
	}
}

func TestClipToolTextStaysWithinTheCapOnAMultiByteBoundary(t *testing.T) {
	// Three-byte runes guarantee the naive head and tail cuts land inside a
	// rune, so the clip has to snap both edges before it can assemble the text.
	text := strings.Repeat("字", 30000)
	clipped := llm.ClipToolText(text)
	if len(clipped) > 32<<10 {
		t.Fatalf("clipped output = %d bytes, want at most 32 KiB", len(clipped))
	}
	if !utf8.ValidString(clipped) {
		t.Fatal("the clip split a multi-byte rune")
	}
	if !strings.Contains(clipped, "\n[output truncated]\n") {
		t.Fatalf("clipped output holds no truncation marker")
	}
	if !strings.HasPrefix(clipped, "字字") || !strings.HasSuffix(clipped, "字") {
		t.Fatalf("clipped output lost its head or its tail: %q ... %q", clipped[:8], clipped[len(clipped)-8:])
	}

	// A four-byte rune at the cap boundary must not grow the output either.
	wide := strings.Repeat("😀", 20000)
	if got := llm.ClipToolText(wide); len(got) > 32<<10 || !utf8.ValidString(got) {
		t.Fatalf("four-byte rune clip = %d bytes, want at most 32 KiB of valid UTF-8", len(got))
	}
}

func TestLoopRejectsUnknownStages(t *testing.T) {
	_, hts := newScript(t, func(int, map[string]any) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageID("nonsense"), nil)
	if _, err := loop.Run(context.Background()); !errors.Is(err, llm.ErrUnknownStage) {
		t.Fatalf("err = %v, want ErrUnknownStage", err)
	}
}

func TestLoopMissingWorkspace(t *testing.T) {
	_, hts := newScript(t, func(int, map[string]any) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, filepath.Join(t.TempDir(), "missing"), spec.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err == nil {
		t.Fatal("Run accepted a missing workspace")
	}
}

func TestLoopFailsClosedWithoutAGate(t *testing.T) {
	workspace := t.TempDir()
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("write", llm.WriteToolName, `{"path":"notes.txt","content":"x"}`)
		}
		return submitReply(executeMarkdown(), "done")
	})
	if _, err := testLoop(t, hts.URL, workspace, spec.StageExecute, nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "notes.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a gated tool ran without a gate: %v", err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], llm.ErrToolNotPermitted.Error()) {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopBuiltinsAllowlist(t *testing.T) {
	workspace := t.TempDir()
	srv, hts := newScript(t, func(int, map[string]any) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) {
		l.Builtins = []string{llm.ReadFileToolName, llm.GrepSearchToolName}
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	names := toolNames(t, srv.request(0))
	for _, want := range []string{llm.ReadFileToolName, llm.GrepSearchToolName, llm.SubmitToolName} {
		if !names[want] {
			t.Fatalf("tool %q is missing from %v", want, names)
		}
	}
	for _, unwanted := range []string{llm.WriteToolName, llm.EditFileToolName, llm.BashToolName, llm.ListToolName, llm.GlobFilesToolName} {
		if names[unwanted] {
			t.Fatalf("tool %q is present in %v", unwanted, names)
		}
	}
}

func TestLoopRejectsUnknownBuiltins(t *testing.T) {
	_, hts := newScript(t, func(int, map[string]any) string {
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *llm.Loop) {
		l.Builtins = []string{"nonsense"}
	})
	if _, err := loop.Run(context.Background()); !errors.Is(err, llm.ErrUnknownBuiltin) {
		t.Fatalf("err = %v, want ErrUnknownBuiltin", err)
	}
}

func toolNames(t *testing.T, request map[string]any) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	items, _ := request["tools"].([]any)
	for _, item := range items {
		tool, _ := item.(map[string]any)
		function, _ := tool["function"].(map[string]any)
		name, _ := function["name"].(string)
		out[name] = true
	}
	return out
}

type listerServer struct {
	requests atomic.Int64
	handler  func(w http.ResponseWriter, r *http.Request)
}

func newListerServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*listerServer, *httptest.Server) {
	t.Helper()
	state := &listerServer{handler: handler}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.requests.Add(1)
		state.handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return state, srv
}

func listerConfig(baseURL string) spec.ModelConfig {
	return spec.ModelConfig{Providers: map[string]spec.Provider{"fake": {BaseURL: baseURL, APIKeyEnv: "FAKE_API_KEY"}}}
}

func openAIModels(ids ...string) []byte {
	data := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		data = append(data, map[string]string{"id": id})
	}
	body, _ := json.Marshal(map[string]any{"data": data})
	return body
}

func TestProviderListerListsTheOpenAIShape(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-key" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write(openAIModels("m2", "m1"))
	})
	lister := llm.NewProviderLister()
	cfg := listerConfig(srv.URL)
	listings := lister.Models(context.Background(), srv.Client(), cfg, stubKeys{"fake": "fake-key"})
	if len(listings) != 1 {
		t.Fatalf("listings = %+v", listings)
	}
	if listings[0].Provider != "fake" || !slices.Equal(listings[0].Models, []string{"m1", "m2"}) || listings[0].Err != "" {
		t.Fatalf("listing = %+v", listings[0])
	}
	if got := state.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestProviderListerFallsBackToAPITags(t *testing.T) {
	_, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusNotFound)
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"m3"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	lister := llm.NewProviderLister()
	listings := lister.Models(context.Background(), srv.Client(), listerConfig(srv.URL+"/v1"), stubKeys{"fake": "fake-key"})
	if len(listings) != 1 || !slices.Equal(listings[0].Models, []string{"m3"}) || listings[0].Err != "" {
		t.Fatalf("listings = %+v", listings)
	}
}

func TestProviderListerSkipsProvidersWithoutKeys(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := llm.NewProviderLister()
	listings := lister.Models(context.Background(), srv.Client(), listerConfig(srv.URL), stubKeys{})
	if len(listings) != 0 {
		t.Fatalf("listings = %+v", listings)
	}
	if got := state.requests.Load(); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

func TestProviderListerCachesAndKeysTheCacheOnTheKey(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := llm.NewProviderLister()
	cfg := listerConfig(srv.URL)
	keys := stubKeys{"fake": "first-key"}
	if got := lister.Models(context.Background(), srv.Client(), cfg, keys); len(got) != 1 {
		t.Fatalf("listings = %+v", got)
	}
	if got := lister.Models(context.Background(), srv.Client(), cfg, keys); len(got) != 1 {
		t.Fatalf("listings = %+v", got)
	}
	if got := state.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want the cached result", got)
	}
	keys["fake"] = "second-key"
	if got := lister.Models(context.Background(), srv.Client(), cfg, keys); len(got) != 1 {
		t.Fatalf("listings = %+v", got)
	}
	if got := state.requests.Load(); got != 2 {
		t.Fatalf("requests = %d, want a refetch for the new key", got)
	}
}

func TestProviderListerInvalidateRefetches(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := llm.NewProviderLister()
	cfg := listerConfig(srv.URL)
	keys := stubKeys{"fake": "fake-key"}
	_ = lister.Models(context.Background(), srv.Client(), cfg, keys)
	lister.Invalidate()
	_ = lister.Models(context.Background(), srv.Client(), cfg, keys)
	if got := state.requests.Load(); got != 2 {
		t.Fatalf("requests = %d, want a refetch after Invalidate", got)
	}
}

func TestProviderListerSkipsExcludedProviders(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := llm.NewProviderLister()
	cfg := listerConfig(srv.URL)
	cfg.ExcludeProviders = []string{"fake"}
	if got := lister.Models(context.Background(), srv.Client(), cfg, stubKeys{"fake": "fake-key"}); len(got) != 0 {
		t.Fatalf("listings = %+v", got)
	}
	if got := state.requests.Load(); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

func TestParseModelIDsHandlesBothShapesAndTheCap(t *testing.T) {
	if got := llm.ParseModelIDs([]byte(`{"data":[{"id":"b"},{"id":"a"},{"id":"a"},{"id":" "}]}`), 0); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("data shape = %v", got)
	}
	if got := llm.ParseModelIDs([]byte(`{"models":[{"name":"d"},{"model":"c"},{"name":""}]}`), 0); !slices.Equal(got, []string{"c", "d"}) {
		t.Fatalf("models shape = %v", got)
	}
	if got := llm.ParseModelIDs([]byte(`{"data":[{"id":"b"},{"id":"a"}]}`), 1); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("cap = %v", got)
	}
	if got := llm.ParseModelIDs([]byte(`not json`), 0); got != nil {
		t.Fatalf("invalid body = %v", got)
	}
}

func TestProviderListerSurvivesParentCancellation(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := llm.NewProviderLister()
	cfg := listerConfig(srv.URL)
	keys := stubKeys{"fake": "fake-key"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	first := lister.Models(ctx, srv.Client(), cfg, keys)
	if len(first) != 1 || !slices.Equal(first[0].Models, []string{"m1"}) || first[0].Err != "" {
		t.Fatalf("listings = %+v", first)
	}
	second := lister.Models(context.Background(), srv.Client(), cfg, keys)
	if len(second) != 1 || !slices.Equal(second[0].Models, []string{"m1"}) || second[0].Err != "" {
		t.Fatalf("listings = %+v", second)
	}
	if got := state.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want the cancelled result to be cached", got)
	}
}
