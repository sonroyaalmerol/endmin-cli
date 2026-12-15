package llm_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var info = llm.MCPServerInfo{Name: "endmin", Version: "1.2.3"}

type reply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   *llm.MCPError   `json:"error"`
	Params  json.RawMessage `json:"params"`
}

type call struct {
	Name string
	Args string
}

type fakeHandler struct {
	mu       sync.Mutex
	tools    []llm.MCPTool
	calls    []call
	response func(c call, progress func(string)) (llm.MCPResult, error)
	ctxFunc  func(ctx context.Context, c call, progress func(string)) (llm.MCPResult, error)
}

func (h *fakeHandler) Tools() []llm.MCPTool {
	return h.tools
}

func (h *fakeHandler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (llm.MCPResult, error) {
	h.mu.Lock()
	c := call{Name: name, Args: string(args)}
	h.calls = append(h.calls, c)
	h.mu.Unlock()
	if h.ctxFunc != nil {
		return h.ctxFunc(ctx, c, progress)
	}
	if h.response == nil {
		return llm.MCPResult{Text: "ok " + name}, nil
	}
	return h.response(c, progress)
}

func (h *fakeHandler) Calls() []call {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]call(nil), h.calls...)
}

func line(id any, method string, params any) string {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(m); err != nil {
		panic(err)
	}
	return strings.TrimSpace(buf.String())
}

func mcpServe(t *testing.T, h llm.MCPHandler, input ...string) []reply {
	t.Helper()
	var out lockedBuffer
	err := llm.MCPServe(context.Background(), strings.NewReader(strings.Join(input, "\n")+"\n"), &out, h, info)
	if err != nil {
		t.Fatalf("Serve err = %v", err)
	}
	return replies(t, out.String())
}

func replies(t *testing.T, out string) []reply {
	t.Helper()
	var list []reply
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 0, 64*1024), 64<<20)
	for scanner.Scan() {
		text := scanner.Text()
		if strings.TrimSpace(text) == "" {
			continue
		}
		var r reply
		if err := json.Unmarshal([]byte(text), &r); err != nil {
			t.Fatalf("reply %q: %v", text, err)
		}
		if r.JSONRPC != "2.0" {
			t.Fatalf("reply %q: jsonrpc = %q", text, r.JSONRPC)
		}
		list = append(list, r)
	}
	return list
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func one(t *testing.T, list []reply) reply {
	t.Helper()
	if len(list) != 1 {
		t.Fatalf("replies = %+v, want exactly one", list)
	}
	return list[0]
}

func expectError(t *testing.T, r reply, code int, contains string) {
	t.Helper()
	if r.Error == nil || r.Error.Code != code || !strings.Contains(r.Error.Message, contains) {
		t.Fatalf("error = %+v, want code %d containing %q", r.Error, code, contains)
	}
	if r.Result != nil {
		t.Fatalf("error reply carries result %s", r.Result)
	}
}

func decode(t *testing.T, raw json.RawMessage, target any) {
	t.Helper()
	if len(raw) == 0 {
		t.Fatalf("missing result")
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("result %s: %v", raw, err)
	}
}

func toolsOf(t *testing.T, desc endmin.Description) []llm.MCPTool {
	t.Helper()
	tools := make([]llm.MCPTool, 0, len(desc.Tools))
	for _, spec := range desc.Tools {
		tools = append(tools, llm.MCPTool{Name: spec.Name, Description: spec.Description, InputSchema: spec.Parameters})
	}
	return tools
}

func TestInitializeNegotiatesProtocolVersion(t *testing.T) {
	h := &fakeHandler{}
	for _, version := range append([]string{"1999-01-01", ""}, llm.MCPProtocolVersions...) {
		list := mcpServe(t, h, line(7, "initialize", map[string]any{"protocolVersion": version, "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "t", "version": "0"}}))
		r := one(t, list)
		if string(r.ID) != "7" || r.Error != nil {
			t.Fatalf("reply = %+v", r)
		}
		var got struct {
			ProtocolVersion string            `json:"protocolVersion"`
			Capabilities    map[string]any    `json:"capabilities"`
			ServerInfo      llm.MCPServerInfo `json:"serverInfo"`
		}
		decode(t, r.Result, &got)
		want := version
		if !contains(llm.MCPProtocolVersions, want) {
			want = llm.MCPLatestProtocolVersion
		}
		if got.ProtocolVersion != want {
			t.Fatalf("protocolVersion = %q, want %q", got.ProtocolVersion, want)
		}
		caps, err := json.Marshal(got.Capabilities)
		if err != nil || string(caps) != `{"tools":{}}` {
			t.Fatalf("capabilities = %s (%v)", caps, err)
		}
		if got.ServerInfo != info {
			t.Fatalf("serverInfo = %+v", got.ServerInfo)
		}
	}
	list := mcpServe(t, h, `{"jsonrpc":"2.0","id":"init-1","method":"initialize","params":{"protocolVersion":"2024-11-05"}}`)
	r := one(t, list)
	var got struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	decode(t, r.Result, &got)
	if string(r.ID) != `"init-1"` || got.ProtocolVersion != "2024-11-05" {
		t.Fatalf("reply = %+v result = %+v", r, got)
	}
}

func TestPingAndNotifications(t *testing.T) {
	h := &fakeHandler{}
	list := mcpServe(t, h,
		"",
		"   ",
		line(nil, "notifications/initialized", map[string]any{}),
		line(nil, "notifications/cancelled", map[string]any{"requestId": 3}),
		line(nil, "notifications/unknown", nil),
		line(nil, "", nil),
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`,
		line(3, "ping", nil),
		line("p", "ping", map[string]any{}),
	)
	if len(list) != 2 {
		t.Fatalf("replies = %+v, want only the two ping replies", list)
	}
	for i, id := range []string{"3", `"p"`} {
		if string(list[i].ID) != id || list[i].Error != nil || string(list[i].Result) != "{}" {
			t.Fatalf("ping reply = %+v", list[i])
		}
	}
}

func TestStrayResponseIsDropped(t *testing.T) {
	for name, stray := range map[string]string{
		"result": `{"jsonrpc":"2.0","id":1,"result":{}}`,
		"error":  `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"boom"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			list := mcpServe(t, &fakeHandler{}, stray, line("p", "ping", nil))
			if len(list) != 1 {
				t.Fatalf("replies = %+v, want only the ping reply", list)
			}
			if string(list[0].ID) != `"p"` || list[0].Error != nil || string(list[0].Result) != "{}" {
				t.Fatalf("ping reply = %+v", list[0])
			}
		})
	}
}

func TestToolsList(t *testing.T) {
	h := &fakeHandler{tools: []llm.MCPTool{
		{Name: "alpha", Description: "First <tool>", InputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)},
		{Name: "beta", Description: "", InputSchema: nil},
		{Name: "gamma", InputSchema: json.RawMessage("  ")},
	}}
	list := mcpServe(t, h, line(1, "tools/list", nil), line(2, "tools/list", map[string]any{}))
	if len(list) != 2 {
		t.Fatalf("replies = %+v", list)
	}
	var got struct {
		Tools []llm.MCPTool `json:"tools"`
	}
	decode(t, list[0].Result, &got)
	want := []llm.MCPTool{
		{Name: "alpha", Description: "First <tool>", InputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)},
		{Name: "beta", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "gamma", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
	if len(got.Tools) != 3 {
		t.Fatalf("tools = %+v", got.Tools)
	}
	for i := range want {
		if got.Tools[i].Name != want[i].Name || got.Tools[i].Description != want[i].Description || !jsonEqual(t, got.Tools[i].InputSchema, want[i].InputSchema) {
			t.Fatalf("tool %d = %+v, want %+v", i, got.Tools[i], want[i])
		}
	}
	decode(t, list[1].Result, &got)
	if len(got.Tools) != 3 {
		t.Fatalf("second list = %s", list[1].Result)
	}
	if !strings.HasPrefix(string(list[1].Result), `{"tools":[{"name":"alpha","description":"First <tool>"`) {
		t.Fatalf("descriptions must not be HTML-escaped: %s", list[1].Result)
	}

	h = &fakeHandler{}
	list = mcpServe(t, h, line(1, "tools/list", nil))
	if string(one(t, list).Result) != `{"tools":[]}` {
		t.Fatalf("empty list = %s", list[0].Result)
	}
}

func TestToolsListFromEngineDescribe(t *testing.T) {
	desc := endmin.Describe(specpkg.ModelConfig{})
	if len(desc.Tools) != 18 {
		t.Fatalf("engine describes %d tools", len(desc.Tools))
	}
	h := &fakeHandler{tools: toolsOf(t, desc)}
	list := mcpServe(t, h, line(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"}), line(2, "tools/list", nil))
	if len(list) != 2 || list[1].Error != nil {
		t.Fatalf("replies = %+v", list)
	}
	var got struct {
		Tools []llm.MCPTool `json:"tools"`
	}
	decode(t, list[1].Result, &got)
	if len(got.Tools) != 18 {
		t.Fatalf("tools = %d, want 18", len(got.Tools))
	}
	for i, spec := range desc.Tools {
		if got.Tools[i].Name != spec.Name || got.Tools[i].Description != spec.Description || !jsonEqual(t, got.Tools[i].InputSchema, spec.Parameters) {
			t.Fatalf("tool %d = %+v, want %+v", i, got.Tools[i], spec)
		}
		var schema struct {
			Type       string `json:"type"`
			Properties map[string]json.RawMessage
		}
		if err := json.Unmarshal(got.Tools[i].InputSchema, &schema); err != nil || schema.Type != "object" {
			t.Fatalf("schema %s: %v", got.Tools[i].InputSchema, err)
		}
	}
}

func TestToolsCallResults(t *testing.T) {
	h := &fakeHandler{response: func(c call, _ func(string)) (llm.MCPResult, error) {
		switch c.Name {
		case "fail":
			return llm.MCPResult{Text: "quota exhausted"}, errors.New("boom")
		case "flag":
			return llm.MCPResult{Text: "invalid stage", IsError: true}, nil
		}
		return llm.MCPResult{Text: "echo " + c.Args}, nil
	}}
	list := mcpServe(t, h,
		line(1, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"path": "a<b.go", "n": 1}}),
		line(2, "tools/call", map[string]any{"name": "bare"}),
		line(3, "tools/call", map[string]any{"name": "fail"}),
		line(4, "tools/call", map[string]any{"name": "flag"}),
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nulls","arguments":null}}`,
	)
	if len(list) != 5 {
		t.Fatalf("replies = %+v", list)
	}
	want := []struct {
		id     string
		result string
	}{
		{"1", `{"content":[{"type":"text","text":"echo {\"n\":1,\"path\":\"a<b.go\"}"}]}`},
		{"2", `{"content":[{"type":"text","text":"echo {}"}]}`},
		{"3", `{"content":[{"type":"text","text":"boom"}],"isError":true}`},
		{"4", `{"content":[{"type":"text","text":"invalid stage"}],"isError":true}`},
		{"5", `{"content":[{"type":"text","text":"echo {}"}]}`},
	}
	for i, w := range want {
		if string(list[i].ID) != w.id || list[i].Error != nil || string(list[i].Result) != w.result {
			t.Fatalf("reply %d = %+v, want id %s result %s", i, list[i], w.id, w.result)
		}
	}
	calls := h.Calls()
	if len(calls) != 5 || calls[0].Name != "echo" || calls[2].Name != "fail" || calls[3].Name != "flag" || calls[4].Args != "{}" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestProtocolErrors(t *testing.T) {
	h := &fakeHandler{}
	list := mcpServe(t, h,
		"{not json",
		line("a", "resources/list", nil),
		line("b", "", nil),
		line("c", "tools/call", map[string]any{"arguments": map[string]any{}}),
		line("d", "tools/call", map[string]any{"name": 5}),
		line("e", "tools/call", map[string]any{"name": "echo", "arguments": []string{"a"}}),
		line("f", "tools/call", nil),
		line("g", "initialize", map[string]any{"protocolVersion": 2025}),
		line("h", "ping", nil),
		"[1,2]",
	)
	if len(list) != 10 {
		t.Fatalf("replies = %+v, want 10", list)
	}
	expectError(t, list[0], llm.MCPCodeParseError, "parse error")
	if string(list[0].ID) != "null" {
		t.Fatalf("parse error id = %s, want null", list[0].ID)
	}
	expectError(t, list[1], llm.MCPCodeMethodNotFound, "unknown method resources/list")
	if string(list[1].ID) != `"a"` {
		t.Fatalf("id = %s", list[1].ID)
	}
	expectError(t, list[2], llm.MCPCodeInvalidRequest, "missing method")
	expectError(t, list[3], llm.MCPCodeInvalidParams, "missing tool name")
	expectError(t, list[4], llm.MCPCodeInvalidParams, "invalid params")
	expectError(t, list[5], llm.MCPCodeInvalidParams, "arguments must be an object")
	expectError(t, list[6], llm.MCPCodeInvalidParams, "missing tool name")
	expectError(t, list[7], llm.MCPCodeInvalidParams, "invalid params")
	if string(list[8].ID) != `"h"` || string(list[8].Result) != "{}" || list[8].Error != nil {
		t.Fatalf("ping reply = %+v", list[8])
	}
	if list[9].Error == nil || list[9].Error.Code != llm.MCPCodeParseError || string(list[9].ID) != "null" {
		t.Fatalf("batch reply = %+v", list[9])
	}
	if calls := h.Calls(); len(calls) != 0 {
		t.Fatalf("handler must not be called for protocol errors: %+v", calls)
	}
}

func TestProgressNotifications(t *testing.T) {
	h := &fakeHandler{response: func(_ call, progress func(string)) (llm.MCPResult, error) {
		if progress == nil {
			return llm.MCPResult{}, errors.New("nil progress")
		}
		progress("first")
		progress("second")
		return llm.MCPResult{Text: "done"}, nil
	}}
	list := mcpServe(t, h, line(1, "tools/call", map[string]any{"name": "slow", "_meta": map[string]any{"progressToken": "tok-1"}}))
	if len(list) != 3 {
		t.Fatalf("replies = %+v, want two progress notifications and one result", list)
	}
	for i, message := range []string{"first", "second"} {
		r := list[i]
		var params struct {
			ProgressToken string `json:"progressToken"`
			Progress      int    `json:"progress"`
			Message       string `json:"message"`
		}
		decode(t, r.Params, &params)
		if r.Method != "notifications/progress" || r.ID != nil || r.Result != nil || r.Error != nil {
			t.Fatalf("progress %d = %+v", i, r)
		}
		if params.ProgressToken != "tok-1" || params.Progress != i+1 || params.Message != message {
			t.Fatalf("progress %d params = %+v", i, params)
		}
	}
	if string(list[2].ID) != "1" || string(list[2].Result) != `{"content":[{"type":"text","text":"done"}]}` {
		t.Fatalf("result = %+v", list[2])
	}

	h = &fakeHandler{response: func(_ call, progress func(string)) (llm.MCPResult, error) {
		progress("ignored")
		return llm.MCPResult{Text: "quiet"}, nil
	}}
	list = mcpServe(t, h,
		line(1, "tools/call", map[string]any{"name": "x"}),
		line(2, "tools/call", map[string]any{"name": "y", "_meta": map[string]any{}}),
		line(3, "tools/call", map[string]any{"name": "z", "_meta": map[string]any{"progressToken": nil}}),
	)
	if len(list) != 3 {
		t.Fatalf("replies = %+v, want only results", list)
	}
	for i, id := range []string{"1", "2", "3"} {
		if string(list[i].ID) != id || list[i].Method != "" || string(list[i].Result) != `{"content":[{"type":"text","text":"quiet"}]}` {
			t.Fatalf("reply %d = %+v", i, list[i])
		}
	}

	h = &fakeHandler{response: func(_ call, progress func(string)) (llm.MCPResult, error) {
		progress("n")
		return llm.MCPResult{Text: "numeric"}, nil
	}}
	list = mcpServe(t, h, line(9, "tools/call", map[string]any{"name": "n", "_meta": map[string]any{"progressToken": 42}}))
	if len(list) != 2 || !strings.Contains(string(list[0].Params), `"progressToken":42`) || !strings.Contains(string(list[0].Params), `"progress":1`) {
		t.Fatalf("numeric token replies = %+v", list)
	}
}

func TestServeOverPipeUntilCancel(t *testing.T) {
	inr, inw := io.Pipe()
	outr, outw := io.Pipe()
	defer func() { _ = inw.Close() }()
	defer func() { _ = outr.Close() }()
	defer func() { _ = outw.Close() }()
	h := &fakeHandler{tools: []llm.MCPTool{{Name: "only"}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- llm.MCPServe(ctx, inr, outw, h, info) }()
	go func() {
		_, _ = fmt.Fprintln(inw, line(1, "initialize", map[string]any{"protocolVersion": "2025-03-26"}))
		_, _ = fmt.Fprintln(inw, line(2, "tools/list", nil))
	}()
	reader := bufio.NewReader(outr)
	var list []reply
	for range 2 {
		text, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read reply: %v", err)
		}
		list = append(list, replies(t, text)...)
	}
	if len(list) != 2 || string(list[0].Result) != `{"protocolVersion":"2025-03-26","capabilities":{"tools":{}},"serverInfo":{"name":"endmin","version":"1.2.3"}}` || string(list[1].Result) != `{"tools":[{"name":"only","description":"","inputSchema":{"type":"object"}}]}` {
		t.Fatalf("replies = %+v", list)
	}
	cancel()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve err = %v, want context.Canceled", err)
		}
	case <-timer.C:
		t.Fatal("Serve did not return after cancel")
	}
}

func TestServeEOFFailureAndLargeLines(t *testing.T) {
	h := &fakeHandler{}
	if err := llm.MCPServe(context.Background(), strings.NewReader(""), io.Discard, h, info); err != nil {
		t.Fatalf("empty input err = %v", err)
	}
	var out lockedBuffer
	if err := llm.MCPServe(context.Background(), strings.NewReader("\n\n"), &out, h, info); err != nil || out.String() != "" {
		t.Fatalf("blank input err = %v out = %q", err, out.String())
	}

	big := strings.Repeat("x", 1024*1024)
	h = &fakeHandler{}
	list := mcpServe(t, h, line(1, "tools/call", map[string]any{"name": "big", "arguments": map[string]any{"prompt": big}}))
	if string(one(t, list).Result) != `{"content":[{"type":"text","text":"ok big"}]}` {
		t.Fatalf("reply = %+v", list[0])
	}
	if calls := h.Calls(); len(calls) != 1 || len(calls[0].Args) != len(big)+len(`{"prompt":""}`) {
		t.Fatalf("call = %d bytes", len(calls[0].Args))
	}

	huge := strings.Repeat("x", 16<<20+1)
	err := llm.MCPServe(context.Background(), strings.NewReader(line(1, "tools/call", map[string]any{"name": "huge", "arguments": map[string]any{"prompt": huge}})+"\n"), io.Discard, h, info)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized line err = %v", err)
	}

	failure := errors.New("stdin broke")
	err = llm.MCPServe(context.Background(), &failingReader{failure}, io.Discard, h, info)
	if !errors.Is(err, failure) {
		t.Fatalf("reader failure err = %v", err)
	}
}

func TestServeReturnsAfterCancelWithCallInFlight(t *testing.T) {
	started := make(chan struct{}, 1)
	h := &fakeHandler{ctxFunc: func(ctx context.Context, _ call, _ func(string)) (llm.MCPResult, error) {
		started <- struct{}{}
		<-ctx.Done()
		return llm.MCPResult{}, ctx.Err()
	}}
	var out lockedBuffer
	inr, inw := io.Pipe()
	defer func() { _ = inw.Close() }()
	defer func() { _ = inr.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- llm.MCPServe(ctx, inr, &out, h, info) }()
	if _, err := fmt.Fprintln(inw, line(1, "tools/call", map[string]any{"name": "slow"})); err != nil {
		t.Fatal(err)
	}
	startTimer := time.NewTimer(10 * time.Second)
	defer startTimer.Stop()
	select {
	case <-started:
	case <-startTimer.C:
		t.Fatal("call never started")
	}
	cancel()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve err = %v, want context.Canceled", err)
		}
	case <-timer.C:
		t.Fatal("Serve did not return after cancel")
	}
	list := replies(t, out.String())
	if len(list) != 1 || string(list[0].ID) != "1" || list[0].Error != nil || !strings.Contains(string(list[0].Result), `"isError":true`) {
		t.Fatalf("replies = %+v, want the in-flight call finished before Serve returned", list)
	}
}

type pipeSession struct {
	t     *testing.T
	inr   *io.PipeReader
	inw   *io.PipeWriter
	outr  *io.PipeReader
	outw  *io.PipeWriter
	done  chan error
	lines []reply
}

func startPipes(t *testing.T, h llm.MCPHandler) *pipeSession {
	t.Helper()
	p := &pipeSession{t: t, done: make(chan error, 1)}
	p.inr, p.inw = io.Pipe()
	p.outr, p.outw = io.Pipe()
	t.Cleanup(func() {
		_ = p.inr.Close()
		_ = p.inw.Close()
		_ = p.outr.Close()
		_ = p.outw.Close()
	})
	go func() { p.done <- llm.MCPServe(context.Background(), p.inr, p.outw, h, info) }()
	return p
}

func (p *pipeSession) send(lines ...string) {
	p.t.Helper()
	for _, text := range lines {
		if _, err := fmt.Fprintln(p.inw, text); err != nil {
			p.t.Fatalf("write request: %v", err)
		}
	}
}

func (p *pipeSession) next() reply {
	p.t.Helper()
	text, err := bufio.NewReader(p.outr).ReadString('\n')
	if err != nil {
		p.t.Fatalf("read reply: %v", err)
	}
	list := replies(p.t, text)
	if len(list) != 1 {
		p.t.Fatalf("replies = %+v, want one", list)
	}
	p.lines = append(p.lines, list[0])
	return list[0]
}

func (p *pipeSession) finish() error {
	p.t.Helper()
	if err := p.inw.Close(); err != nil {
		p.t.Fatalf("close stdin: %v", err)
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-p.done:
		return err
	case <-timer.C:
		p.t.Fatal("Serve did not return")
		return nil
	}
}

func stillRunning(t *testing.T, done <-chan error) {
	t.Helper()
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	select {
	case err := <-done:
		t.Fatalf("Serve returned early with %v while a call was in flight", err)
	case <-timer.C:
	}
}

func TestPingAnsweredWhileCallIsBlocked(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	h := &fakeHandler{ctxFunc: func(_ context.Context, c call, _ func(string)) (llm.MCPResult, error) {
		started <- struct{}{}
		<-release
		return llm.MCPResult{Text: "slow " + c.Name}, nil
	}}
	p := startPipes(t, h)
	p.send(line(1, "tools/call", map[string]any{"name": "first"}), line(2, "ping", nil))
	<-started
	stillRunning(t, p.done)
	if r := p.next(); string(r.ID) != "2" || string(r.Result) != "{}" || r.Error != nil || r.Method != "" {
		t.Fatalf("first reply = %+v, want the ping reply for id 2 while the call is blocked", r)
	}
	close(release)
	if r := p.next(); string(r.ID) != "1" || string(r.Result) != `{"content":[{"type":"text","text":"slow first"}]}` || r.Error != nil {
		t.Fatalf("second reply = %+v, want the call result for id 1", r)
	}
	if err := p.finish(); err != nil {
		t.Fatalf("Serve err = %v", err)
	}
	if calls := h.Calls(); len(calls) != 1 || calls[0].Name != "first" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestToolCallsRunOneAtATimeInOrder(t *testing.T) {
	h := &fakeHandler{}
	var active, peak atomic.Int32
	var order []string
	h.ctxFunc = func(_ context.Context, c call, _ func(string)) (llm.MCPResult, error) {
		if n := active.Add(1); n > peak.Load() {
			peak.Store(n)
		}
		time.Sleep(20 * time.Millisecond)
		active.Add(-1)
		h.mu.Lock()
		order = append(order, c.Name)
		h.mu.Unlock()
		return llm.MCPResult{Text: c.Name}, nil
	}
	p := startPipes(t, h)
	p.send(line(1, "tools/call", map[string]any{"name": "a"}), line(2, "tools/call", map[string]any{"name": "b"}), line(3, "tools/call", map[string]any{"name": "c"}))
	for i, id := range []string{"1", "2", "3"} {
		if r := p.next(); string(r.ID) != id || string(r.Result) != fmt.Sprintf(`{"content":[{"type":"text","text":"%c"}]}`, 'a'+i) {
			t.Fatalf("reply %d = %+v", i, r)
		}
	}
	if err := p.finish(); err != nil {
		t.Fatalf("Serve err = %v", err)
	}
	if peak.Load() != 1 {
		t.Fatalf("peak concurrency = %d, want 1", peak.Load())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(order, []string{"a", "b", "c"}) {
		t.Fatalf("order = %q", order)
	}
}

func TestServeWaitsForInFlightCallOnEOF(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	h := &fakeHandler{ctxFunc: func(_ context.Context, _ call, _ func(string)) (llm.MCPResult, error) {
		started <- struct{}{}
		<-release
		return llm.MCPResult{Text: "finished after EOF"}, nil
	}}
	p := startPipes(t, h)
	p.send(line(1, "tools/call", map[string]any{"name": "slow"}))
	<-started
	if err := p.inw.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	stillRunning(t, p.done)
	close(release)
	if r := p.next(); string(r.ID) != "1" || string(r.Result) != `{"content":[{"type":"text","text":"finished after EOF"}]}` {
		t.Fatalf("reply = %+v", r)
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-p.done:
		if err != nil {
			t.Fatalf("Serve err = %v", err)
		}
	case <-timer.C:
		t.Fatal("Serve did not return after the in-flight call finished")
	}
}

func TestCancelledNotificationCancelsCallContext(t *testing.T) {
	started := make(chan string, 2)
	h := &fakeHandler{ctxFunc: func(ctx context.Context, c call, _ func(string)) (llm.MCPResult, error) {
		started <- c.Name
		<-ctx.Done()
		return llm.MCPResult{}, ctx.Err()
	}}
	p := startPipes(t, h)
	p.send(line(7, "tools/call", map[string]any{"name": "running"}))
	if name := <-started; name != "running" {
		t.Fatalf("started %q, want running", name)
	}
	p.send(
		line("call-9", "tools/call", map[string]any{"name": "queued"}),
		line(nil, "notifications/cancelled", map[string]any{"requestId": 404}),
		line(nil, "notifications/cancelled", map[string]any{"requestId": "call-9"}),
		line(nil, "notifications/cancelled", nil),
	)
	p.send(line(nil, "notifications/cancelled", map[string]any{"requestId": 7}))
	expectError(t, p.next(), llm.MCPCodeCancelled, "request cancelled")
	if r := p.lines[len(p.lines)-1]; string(r.ID) != "7" {
		t.Fatalf("cancelled reply = %+v, want id 7", r)
	}
	expectError(t, p.next(), llm.MCPCodeCancelled, "request cancelled")
	if r := p.lines[len(p.lines)-1]; string(r.ID) != `"call-9"` {
		t.Fatalf("cancelled reply = %+v, want id call-9", r)
	}
	select {
	case name := <-started:
		t.Fatalf("a cancelled queued call must not run, got %q", name)
	default:
	}
	if err := p.finish(); err != nil {
		t.Fatalf("Serve err = %v", err)
	}
	if calls := h.Calls(); len(calls) != 1 || calls[0].Name != "running" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestCancelledCallKeepsHandlerResult(t *testing.T) {
	started := make(chan struct{}, 1)
	h := &fakeHandler{ctxFunc: func(ctx context.Context, _ call, _ func(string)) (llm.MCPResult, error) {
		started <- struct{}{}
		<-ctx.Done()
		return llm.MCPResult{Text: "partial", IsError: true}, nil
	}}
	p := startPipes(t, h)
	p.send(line(1, "tools/call", map[string]any{"name": "slow"}))
	<-started
	p.send(line(nil, "notifications/cancelled", map[string]any{"requestId": 1}))
	if r := p.next(); string(r.ID) != "1" || r.Error != nil || string(r.Result) != `{"content":[{"type":"text","text":"partial"}],"isError":true}` {
		t.Fatalf("reply = %+v, want the handler result", r)
	}
	if err := p.finish(); err != nil {
		t.Fatalf("Serve err = %v", err)
	}
}

func TestProgressStillFlowsDuringBlockedCall(t *testing.T) {
	progressed := make(chan string, 1)
	release := make(chan struct{})
	h := &fakeHandler{ctxFunc: func(_ context.Context, _ call, progress func(string)) (llm.MCPResult, error) {
		progressed <- "working"
		progress("working")
		<-release
		return llm.MCPResult{Text: "done"}, nil
	}}
	p := startPipes(t, h)
	p.send(line(1, "tools/call", map[string]any{"name": "slow", "_meta": map[string]any{"progressToken": "tok"}}))
	<-progressed
	first := p.next()
	if first.Method != "notifications/progress" || string(first.Params) != `{"progressToken":"tok","progress":1,"message":"working"}` {
		t.Fatalf("first reply = %+v, want the progress notification", first)
	}
	p.send(line(2, "ping", nil))
	if r := p.next(); string(r.ID) != "2" || string(r.Result) != "{}" {
		t.Fatalf("second reply = %+v, want the ping reply", r)
	}
	close(release)
	if r := p.next(); string(r.ID) != "1" || string(r.Result) != `{"content":[{"type":"text","text":"done"}]}` {
		t.Fatalf("third reply = %+v", r)
	}
	if err := p.finish(); err != nil {
		t.Fatalf("Serve err = %v", err)
	}
}

func TestWriteFailureEndsServe(t *testing.T) {
	h := &fakeHandler{}
	inr, inw := io.Pipe()
	defer func() { _ = inw.Close() }()
	defer func() { _ = inr.Close() }()
	done := make(chan error, 1)
	go func() { done <- llm.MCPServe(context.Background(), inr, failingWriter{}, h, info) }()
	if _, err := fmt.Fprintln(inw, line(1, "ping", nil)); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "stdout closed") {
			t.Fatalf("Serve err = %v, want the write failure", err)
		}
	case <-timer.C:
		t.Fatal("Serve kept running after a write failure")
	}
}

type failingReader struct{ err error }

func (r *failingReader) Read([]byte) (int, error) { return 0, r.err }

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

func contains(list []string, value string) bool {
	return slices.Contains(list, value)
}

func jsonEqual(t *testing.T, got, want json.RawMessage) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got %s: %v", got, err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("want %s: %v", want, err)
	}
	return reflect.DeepEqual(g, w)
}

type clientHandler struct {
	tools []llm.MCPTool
	call  func(ctx context.Context, name string, args json.RawMessage) (llm.MCPResult, error)
	calls chan string
}

func (h *clientHandler) Tools() []llm.MCPTool {
	return h.tools
}

func (h *clientHandler) Call(ctx context.Context, name string, args json.RawMessage, _ func(string)) (llm.MCPResult, error) {
	if h.calls != nil {
		h.calls <- name
	}
	return h.call(ctx, name, args)
}

func newConn(t *testing.T, h llm.MCPHandler) *llm.MCPConn {
	t.Helper()
	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()
	serveDone := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		if err := clientToServerW.Close(); err != nil {
			t.Errorf("close client write: %v", err)
		}
		if err := serverToClientW.Close(); err != nil {
			t.Errorf("close server write: %v", err)
		}
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case err := <-serveDone:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("serve: %v", err)
			}
		case <-timer.C:
		}
	})
	go func() {
		serveDone <- llm.MCPServe(ctx, clientToServerR, serverToClientW, h, llm.MCPServerInfo{Name: "fake", Version: "1"})
	}()
	return llm.NewMCPConn(t.Context(), serverToClientR, clientToServerW, llm.MCPServerInfo{Name: "fake", Version: "1"})
}

func TestConnInitializeListAndCall(t *testing.T) {
	handler := &clientHandler{
		tools: []llm.MCPTool{{Name: "workflow_handoff", Description: "hand off", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		call: func(_ context.Context, name string, args json.RawMessage) (llm.MCPResult, error) {
			return llm.MCPResult{Text: name + " " + string(args)}, nil
		},
	}
	conn := newConn(t, handler)
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err := conn.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	tools, err := conn.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "workflow_handoff" {
		t.Fatalf("tools = %+v", tools)
	}
	result, err := conn.CallTool(t.Context(), "workflow_handoff", json.RawMessage(`{"outcome":"accept"}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || result.Text != `workflow_handoff {"outcome":"accept"}` {
		t.Fatalf("result = %+v", result)
	}
}

func TestConnCallErrorResult(t *testing.T) {
	handler := &clientHandler{
		call: func(context.Context, string, json.RawMessage) (llm.MCPResult, error) {
			return llm.MCPResult{Text: "the tool failed", IsError: true}, nil
		},
	}
	conn := newConn(t, handler)
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err := conn.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	result, err := conn.CallTool(t.Context(), "read", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || result.Text != "the tool failed" {
		t.Fatalf("result = %+v", result)
	}
}

func TestConnCallCancelSendsNotification(t *testing.T) {
	cancelled := make(chan struct{})
	handler := &clientHandler{
		call: func(ctx context.Context, _ string, _ json.RawMessage) (llm.MCPResult, error) {
			<-ctx.Done()
			close(cancelled)
			return llm.MCPResult{}, ctx.Err()
		},
	}
	conn := newConn(t, handler)
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err := conn.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := conn.CallTool(ctx, "slow", json.RawMessage(`{}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context error", err)
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-cancelled:
	case <-timer.C:
		t.Fatal("the server call was not cancelled")
	}
}

func TestConnAnswersRootsList(t *testing.T) {
	roots := []string{t.TempDir(), t.TempDir()}
	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()
	conn := llm.NewMCPConn(t.Context(), serverToClientR, clientToServerW, llm.MCPServerInfo{Name: "fake", Version: "1"})
	conn.SetRoots(roots)
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	go func() {
		if err := json.NewEncoder(serverToClientW).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "roots/list"}); err != nil {
			t.Errorf("write request: %v", err)
		}
	}()
	var reply struct {
		Result struct {
			Roots []struct {
				URI  string `json:"uri"`
				Name string `json:"name"`
			} `json:"roots"`
		} `json:"result"`
	}
	if err := json.NewDecoder(clientToServerR).Decode(&reply); err != nil {
		t.Fatal(err)
	}
	if len(reply.Result.Roots) != len(roots) {
		t.Fatalf("roots = %+v, want %v", reply.Result.Roots, roots)
	}
	for i, root := range reply.Result.Roots {
		if root.URI != "file://"+filepath.ToSlash(roots[i]) || root.Name != filepath.Base(roots[i]) {
			t.Fatalf("root = %+v, want %q", root, roots[i])
		}
	}
}

func TestConnCloseFailsPendingCalls(t *testing.T) {
	blocked := make(chan struct{})
	handler := &clientHandler{
		call: func(ctx context.Context, _ string, _ json.RawMessage) (llm.MCPResult, error) {
			close(blocked)
			<-ctx.Done()
			return llm.MCPResult{}, ctx.Err()
		},
	}
	conn := newConn(t, handler)
	if err := conn.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := conn.CallTool(t.Context(), "slow", json.RawMessage(`{}`))
		done <- err
	}()
	startTimer := time.NewTimer(2 * time.Second)
	defer startTimer.Stop()
	select {
	case <-blocked:
	case <-startTimer.C:
		t.Fatal("the call never started")
	}
	if err := conn.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
	doneTimer := time.NewTimer(2 * time.Second)
	defer doneTimer.Stop()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the pending call must fail")
		}
	case <-doneTimer.C:
		t.Fatal("the pending call was not released")
	}
}
