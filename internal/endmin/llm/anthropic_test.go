package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

type anthropicCall struct {
	Method         string
	Path           string
	APIKey         string
	Version        string
	Authorization  string
	Accept         string
	Body           map[string]any
	RawBody        string
	RequestHeaders http.Header
}

type anthropicServer struct {
	mu       sync.Mutex
	calls    []anthropicCall
	reply    string
	stream   []string
	status   int
	streamed bool
}

func newAnthropicServer(t *testing.T) (*anthropicServer, *httptest.Server) {
	t.Helper()
	srv := &anthropicServer{status: http.StatusOK}
	srv.reply = `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`
	hts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var parsed map[string]any
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Errorf("decode body: %v", err)
		}
		srv.mu.Lock()
		srv.calls = append(srv.calls, anthropicCall{
			Method:         r.Method,
			Path:           r.URL.Path,
			APIKey:         r.Header.Get("x-api-key"),
			Version:        r.Header.Get("anthropic-version"),
			Authorization:  r.Header.Get("Authorization"),
			Accept:         r.Header.Get("Accept"),
			Body:           parsed,
			RawBody:        string(body),
			RequestHeaders: r.Header.Clone(),
		})
		reply, status, stream, chunks := srv.reply, srv.status, srv.streamed, srv.stream
		srv.mu.Unlock()
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(status)
			for _, chunk := range chunks {
				if _, err := io.WriteString(w, chunk); err != nil {
					return
				}
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if _, err := io.WriteString(w, reply); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}))
	t.Cleanup(hts.Close)
	return srv, hts
}

func (s *anthropicServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *anthropicServer) call(index int) anthropicCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[index]
}

func anthropicClient(url string) *llm.Client {
	return &llm.Client{
		Providers: map[string]modelconfig.Provider{
			"anthropic": {BaseURL: url, API: modelconfig.DialectAnthropicMessages, Tools: modelconfig.BoolPtr(true)},
		},
		Keys: keys{"anthropic": testKey},
	}
}

func anthropicRequest() llm.ChatRequest {
	return llm.ChatRequest{
		Provider: "anthropic",
		Model:    "claude-sonnet-4-5",
		Messages: []llm.Message{
			{Role: "system", Content: "be brief"},
			{Role: "user", Content: "go"},
		},
		Tools: []llm.ToolSpec{{
			Name:        "read",
			Description: "Read a file",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
		MaxTokens: 256,
	}
}

func TestAnthropicRequestWire(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), anthropicRequest()); err != nil {
		t.Fatal(err)
	}
	call := srv.call(0)
	if call.Method != http.MethodPost {
		t.Fatalf("method = %s", call.Method)
	}
	if !strings.HasSuffix(call.Path, llm.AnthropicMessagesPath) {
		t.Fatalf("path = %q, want the native %s endpoint", call.Path, llm.AnthropicMessagesPath)
	}
	if call.APIKey != testKey {
		t.Fatalf("x-api-key = %q", call.APIKey)
	}
	if call.Version == "" {
		t.Fatal("anthropic-version header is missing")
	}
	if call.Authorization != "" {
		t.Fatalf("Authorization = %q, want the native dialect to use x-api-key only", call.Authorization)
	}
	if call.Body["model"] != "claude-sonnet-4-5" || call.Body["max_tokens"] != float64(256) {
		t.Fatalf("body = %v", call.Body)
	}
	if _, ok := call.Body["messages"].([]any); !ok {
		t.Fatalf("messages = %v", call.Body["messages"])
	}
}

func TestAnthropicDefaultMaxTokens(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.MaxTokens = 0
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got, ok := srv.call(0).Body["max_tokens"].(float64); !ok || got <= 0 {
		t.Fatalf("max_tokens = %v, want a positive default", srv.call(0).Body["max_tokens"])
	}
}

func TestAnthropicCacheBreakpoints(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.CacheRetention = "short"
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	system, ok := body["system"].([]any)
	if !ok || len(system) == 0 {
		t.Fatalf("system = %v", body["system"])
	}
	if control, ok := system[len(system)-1].(map[string]any)["cache_control"].(map[string]any); !ok || control["type"] != "ephemeral" {
		t.Fatalf("system cache_control = %v", system[len(system)-1])
	}
	if _, ok := system[len(system)-1].(map[string]any)["cache_control"].(map[string]any)["ttl"]; ok {
		t.Fatalf("a short retention must not send a ttl: %v", system[len(system)-1])
	}
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) == 0 {
		t.Fatalf("tools = %v", body["tools"])
	}
	if _, ok := tools[len(tools)-1].(map[string]any)["cache_control"].(map[string]any); !ok {
		t.Fatalf("last tool cache_control = %v", tools[len(tools)-1])
	}
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) == 0 {
		t.Fatalf("messages = %v", body["messages"])
	}
	last := messages[len(messages)-1].(map[string]any)
	blocks, ok := last["content"].([]any)
	if !ok || len(blocks) == 0 {
		t.Fatalf("last message content = %v", last["content"])
	}
	if _, ok := blocks[len(blocks)-1].(map[string]any)["cache_control"].(map[string]any); !ok {
		t.Fatalf("last user block cache_control = %v", blocks[len(blocks)-1])
	}
}

func TestAnthropicCacheRetentionLongAndNone(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	long := anthropicRequest()
	long.CacheRetention = "long"
	if _, err := client.Complete(context.Background(), long); err != nil {
		t.Fatal(err)
	}
	system := srv.call(0).Body["system"].([]any)
	control, ok := system[len(system)-1].(map[string]any)["cache_control"].(map[string]any)
	if !ok || control["ttl"] != "1h" {
		t.Fatalf("long retention cache_control = %v, want a 1h ttl", system[len(system)-1])
	}

	disabled := anthropicRequest()
	disabled.CacheRetention = "none"
	if _, err := client.Complete(context.Background(), disabled); err != nil {
		t.Fatal(err)
	}
	if raw := srv.call(1).RawBody; strings.Contains(raw, "cache_control") {
		t.Fatalf("a none retention still sent cache_control: %s", raw)
	}
}

func TestAnthropicCoalescesToolResults(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.Messages = []llm.Message{
		{Role: "user", Content: "go"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "read", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "a", Content: "first"},
		{Role: "tool", ToolCallID: "b", Content: "second"},
	}
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	messages, ok := srv.call(0).Body["messages"].([]any)
	if !ok {
		t.Fatalf("messages = %v", srv.call(0).Body["messages"])
	}
	if len(messages) != 3 {
		t.Fatalf("messages = %v, want user, assistant and one coalesced user", messages)
	}
	for i, raw := range messages {
		message := raw.(map[string]any)
		if i == 0 && message["role"] != "user" {
			t.Fatalf("message %d = %v", i, message)
		}
		if i == 1 && message["role"] != "assistant" {
			t.Fatalf("message %d = %v", i, message)
		}
		if i == 2 && message["role"] != "user" {
			t.Fatalf("tool results must become a user message: %v", message)
		}
	}
	last := messages[2].(map[string]any)
	blocks := last["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("tool result blocks = %v, want two", blocks)
	}
	for i, want := range []string{"a", "b"} {
		block := blocks[i].(map[string]any)
		if block["type"] != "tool_result" || block["tool_use_id"] != want {
			t.Fatalf("block %d = %v", i, block)
		}
	}
}

func TestAnthropicToolChoiceMapping(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	for _, tc := range []struct {
		name   string
		choice llm.ToolChoice
		want   string
	}{
		{"tool", llm.ToolChoice{Type: "tool", Name: "read"}, "tool"},
		{"function", llm.ToolChoice{Type: "function", Name: "read"}, "tool"},
		{"any", llm.ToolChoice{Type: "any"}, "any"},
		{"none", llm.ToolChoice{Type: "none"}, "none"},
		{"auto", llm.ToolChoice{Type: "auto"}, "auto"},
	} {
		req := anthropicRequest()
		choice := tc.choice
		req.ToolChoice = &choice
		if _, err := client.Complete(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got, ok := srv.call(srv.count() - 1).Body["tool_choice"].(map[string]any)
		if !ok || got["type"] != tc.want {
			t.Fatalf("%s: tool_choice = %v, want type %q", tc.name, srv.count(), tc.want)
		}
		if tc.want == "tool" {
			if got["name"] != "read" {
				t.Fatalf("%s: tool_choice = %v, want the tool name", tc.name, got)
			}
		}
	}
}

func TestAnthropicResponseDecode(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.reply = `{
		"content": [
			{"type": "thinking", "thinking": "weigh the options"},
			{"type": "text", "text": "here"},
			{"type": "tool_use", "id": "call_1", "name": "read", "input": {"path": "a.go"}}
		],
		"stop_reason": "tool_use",
		"usage": {"input_tokens": 100, "output_tokens": 20, "cache_read_input_tokens": 60, "cache_creation_input_tokens": 10}
	}`
	response, err := anthropicClient(hts.URL).Complete(context.Background(), anthropicRequest())
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "here" {
		t.Fatalf("content = %q", response.Content)
	}
	if response.Reasoning != "weigh the options" {
		t.Fatalf("reasoning = %q", response.Reasoning)
	}
	if response.FinishReason != "tool_calls" {
		t.Fatalf("finish reason = %q", response.FinishReason)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].ID != "call_1" || response.ToolCalls[0].Name != "read" {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
	var arguments map[string]any
	if err := json.Unmarshal([]byte(response.ToolCalls[0].Arguments), &arguments); err != nil {
		t.Fatalf("tool arguments = %q: %v", response.ToolCalls[0].Arguments, err)
	}
	if arguments["path"] != "a.go" {
		t.Fatalf("tool arguments = %v", arguments)
	}
	usage, ok := llm.ParseUsage(response.Usage)
	if !ok {
		t.Fatalf("usage = %s, want a parseable payload", response.Usage)
	}
	if usage.PromptTokens != 170 || usage.CompletionTokens != 20 || usage.CacheReadTokens != 60 || usage.CacheWriteTokens != 10 {
		t.Fatalf("usage = %+v, want the normalized anthropic split", usage)
	}
}

func TestAnthropicStopReasonMapping(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	for raw, want := range map[string]string{
		"end_turn":      "stop",
		"stop_sequence": "stop",
		"max_tokens":    "length",
		"tool_use":      "tool_calls",
		"refusal":       "content_filter",
	} {
		srv.reply = `{"content":[{"type":"text","text":"x"}],"stop_reason":"` + raw + `"}`
		response, err := client.Complete(context.Background(), anthropicRequest())
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if response.FinishReason != want {
			t.Fatalf("%s: finish reason = %q, want %q", raw, response.FinishReason, want)
		}
	}
}

func TestAnthropicProviderError(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.reply = `{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`
	_, err := anthropicClient(hts.URL).Complete(context.Background(), anthropicRequest())
	if err == nil || !strings.Contains(err.Error(), "overloaded") {
		t.Fatalf("err = %v, want the provider error message", err)
	}
}

func anthropicSSE(events ...string) []string {
	out := make([]string, 0, len(events))
	for _, event := range events {
		out = append(out, "event: ignored\n\ndata: "+event+"\n\n")
	}
	out = append(out, "data: [DONE]\n\n")
	return out
}

func TestAnthropicStreaming(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.streamed = true
	srv.stream = anthropicSSE(
		`{"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":2000,"cache_creation_input_tokens":300}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"think"}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hel"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"lo"}}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_1","name":"read"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"a.go\"}"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	)
	var deltas []llm.Delta
	response, err := anthropicClient(hts.URL).Stream(context.Background(), anthropicRequest(), func(delta llm.Delta) {
		deltas = append(deltas, delta)
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "Hello" {
		t.Fatalf("content = %q", response.Content)
	}
	if response.Reasoning != "think" {
		t.Fatalf("reasoning = %q", response.Reasoning)
	}
	if response.FinishReason != "tool_calls" {
		t.Fatalf("finish reason = %q", response.FinishReason)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].Arguments != `{"path":"a.go"}` || response.ToolCalls[0].ID != "call_1" || response.ToolCalls[0].Name != "read" {
		t.Fatalf("tool calls = %+v", response.ToolCalls)
	}
	if len(deltas) < 3 {
		t.Fatalf("deltas = %+v, want the streamed reasoning and text", deltas)
	}
	usage, ok := llm.ParseUsage(response.Usage)
	if !ok {
		t.Fatalf("usage = %s, want the merged usage payload", response.Usage)
	}
	if usage.PromptTokens != 2400 || usage.CompletionTokens != 9 || usage.CacheReadTokens != 2000 || usage.CacheWriteTokens != 300 {
		t.Fatalf("usage = %+v, want message_start prompt plus message_delta output", usage)
	}
	if call := srv.call(0); call.Accept != "text/event-stream, application/json" {
		t.Fatalf("accept = %q", call.Accept)
	}
}

func TestAnthropicCoalescesConsecutiveAssistantTurns(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.Messages = []llm.Message{
		{Role: "user", Content: "go"},
		{Role: "assistant", Content: "first half"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "read", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "a", Content: "output"},
		{Role: "assistant", Content: "done"},
	}
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	messages, ok := srv.call(0).Body["messages"].([]any)
	if !ok {
		t.Fatalf("messages = %v", srv.call(0).Body["messages"])
	}
	var roles []string
	for _, raw := range messages {
		roles = append(roles, raw.(map[string]any)["role"].(string))
	}
	want := []string{"user", "assistant", "user", "assistant"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	blocks, ok := messages[1].(map[string]any)["content"].([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("coalesced assistant blocks = %v, want the text and the tool_use", messages[1])
	}
	if blocks[0].(map[string]any)["type"] != "text" || blocks[1].(map[string]any)["type"] != "tool_use" {
		t.Fatalf("coalesced assistant blocks = %v", blocks)
	}
}

func TestAnthropicReasoningEffortEnablesThinking(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	client := anthropicClient(hts.URL)
	for _, tc := range []struct {
		effort string
		budget float64
	}{
		{"low", 2048},
		{"medium", 4096},
		{"high", 8192},
		{"xhigh", 16384},
		{"MAX", 16384},
	} {
		req := anthropicRequest()
		req.ReasoningEffort = tc.effort
		if _, err := client.Complete(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", tc.effort, err)
		}
		body := srv.call(srv.count() - 1).Body
		thinking, ok := body["thinking"].(map[string]any)
		if !ok {
			t.Fatalf("%s: thinking = %v, want an enabled budget", tc.effort, body["thinking"])
		}
		if thinking["type"] != "enabled" || thinking["budget_tokens"] != tc.budget {
			t.Fatalf("%s: thinking = %v, want budget %v", tc.effort, thinking, tc.budget)
		}
		maxTokens, ok := body["max_tokens"].(float64)
		if !ok || maxTokens <= tc.budget {
			t.Fatalf("%s: max_tokens = %v, want it above the %v budget", tc.effort, body["max_tokens"], tc.budget)
		}
	}
	for _, effort := range []string{"", "none", "off"} {
		req := anthropicRequest()
		req.ReasoningEffort = effort
		if _, err := client.Complete(context.Background(), req); err != nil {
			t.Fatalf("%q: %v", effort, err)
		}
		if _, ok := srv.call(srv.count() - 1).Body["thinking"]; ok {
			t.Fatalf("%q sent a thinking config: %v", effort, srv.call(srv.count() - 1).Body["thinking"])
		}
	}
}

func TestAnthropicCacheBreakpointsSkipToolResults(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	req := anthropicRequest()
	req.CacheRetention = "short"
	req.Messages = []llm.Message{
		{Role: "system", Content: "be brief"},
		{Role: "system", Content: "and exact"},
		{Role: "user", Content: "go"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "read", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "a", Content: "first"},
		{Role: "tool", ToolCallID: "b", Content: "second"},
	}
	req.Tools = append(req.Tools, llm.ToolSpec{
		Name:        "write",
		Description: "Write a file",
		Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
	})
	if _, err := anthropicClient(hts.URL).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	body := srv.call(0).Body
	marked := 0
	for _, raw := range body["system"].([]any) {
		if _, ok := raw.(map[string]any)["cache_control"].(map[string]any); ok {
			marked++
		}
	}
	for _, raw := range body["tools"].([]any) {
		if _, ok := raw.(map[string]any)["cache_control"].(map[string]any); ok {
			marked++
		}
	}
	for _, raw := range body["messages"].([]any) {
		for _, block := range raw.(map[string]any)["content"].([]any) {
			typed := block.(map[string]any)
			control, ok := typed["cache_control"].(map[string]any)
			if !ok {
				continue
			}
			if typed["type"] == "tool_result" {
				t.Fatalf("a tool_result block carries cache_control: %v", typed)
			}
			if control["type"] != "ephemeral" {
				t.Fatalf("cache_control = %v", control)
			}
			marked++
		}
	}
	if marked > 4 {
		t.Fatalf("cache breakpoints = %d, want at most 4", marked)
	}
	if marked < 3 {
		t.Fatalf("cache breakpoints = %d, want the system, tool and user anchors", marked)
	}
}

func TestAnthropicStreamRequiresMessageStop(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.streamed = true
	srv.stream = anthropicSSE(
		`{"type":"message_start","message":{"usage":{"input_tokens":10}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"half"}}`,
	)
	_, err := anthropicClient(hts.URL).Stream(context.Background(), anthropicRequest(), nil)
	if !errors.Is(err, llm.ErrStreamIncomplete) {
		t.Fatalf("err = %v, want ErrStreamIncomplete for a stream without message_stop", err)
	}
}

func TestAnthropicStreamMergesUsageCumulatively(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.streamed = true
	srv.stream = anthropicSSE(
		`{"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":2000,"cache_creation_input_tokens":300}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":0,"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	)
	response, err := anthropicClient(hts.URL).Stream(context.Background(), anthropicRequest(), nil)
	if err != nil {
		t.Fatal(err)
	}
	usage, ok := llm.ParseUsage(response.Usage)
	if !ok {
		t.Fatalf("usage = %s", response.Usage)
	}
	if usage.PromptTokens != 2400 || usage.CompletionTokens != 9 || usage.CacheReadTokens != 2000 || usage.CacheWriteTokens != 300 {
		t.Fatalf("usage = %+v, want the prompt counts kept while the output count is replaced", usage)
	}
}

func TestAnthropicStreamingError(t *testing.T) {
	srv, hts := newAnthropicServer(t)
	srv.streamed = true
	srv.stream = anthropicSSE(
		`{"type":"message_start","message":{"usage":{"input_tokens":10}}}`,
		`{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`,
	)
	_, err := anthropicClient(hts.URL).Stream(context.Background(), anthropicRequest(), nil)
	if err == nil || !strings.Contains(err.Error(), "overloaded") {
		t.Fatalf("err = %v, want the streamed provider error", err)
	}
}
