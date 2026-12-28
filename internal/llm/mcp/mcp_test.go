package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

var info = mcp.ServerInfo{Name: "endmin", Version: "1.2.3"}

type reply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   *mcp.Error      `json:"error"`
	Params  json.RawMessage `json:"params"`
}

type call struct {
	Name string
	Args string
}

type fakeHandler struct {
	mu       sync.Mutex
	tools    []mcp.Tool
	calls    []call
	response func(c call, progress func(string)) (mcp.Result, error)
	ctxFunc  func(ctx context.Context, c call, progress func(string)) (mcp.Result, error)
}

func (h *fakeHandler) Tools() []mcp.Tool {
	return h.tools
}

func (h *fakeHandler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	h.mu.Lock()
	c := call{Name: name, Args: string(args)}
	h.calls = append(h.calls, c)
	h.mu.Unlock()
	if h.ctxFunc != nil {
		return h.ctxFunc(ctx, c, progress)
	}
	if h.response == nil {
		return mcp.Result{Text: "ok " + name}, nil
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

func mcpServe(t *testing.T, h mcp.Handler, input ...string) []reply {
	t.Helper()
	var out lockedBuffer
	err := mcp.Serve(context.Background(), strings.NewReader(strings.Join(input, "\n")+"\n"), &out, h, info)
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
	expectError(t, list[0], mcp.CodeParseError, "parse error")
	if string(list[0].ID) != "null" {
		t.Fatalf("parse error id = %s, want null", list[0].ID)
	}
	expectError(t, list[1], mcp.CodeMethodNotFound, "unknown method resources/list")
	if string(list[1].ID) != `"a"` {
		t.Fatalf("id = %s", list[1].ID)
	}
	expectError(t, list[2], mcp.CodeInvalidRequest, "missing method")
	expectError(t, list[3], mcp.CodeInvalidParams, "missing tool name")
	expectError(t, list[4], mcp.CodeInvalidParams, "invalid params")
	expectError(t, list[5], mcp.CodeInvalidParams, "arguments must be an object")
	expectError(t, list[6], mcp.CodeInvalidParams, "missing tool name")
	expectError(t, list[7], mcp.CodeInvalidParams, "invalid params")
	if string(list[8].ID) != `"h"` || string(list[8].Result) != "{}" || list[8].Error != nil {
		t.Fatalf("ping reply = %+v", list[8])
	}
	if list[9].Error == nil || list[9].Error.Code != mcp.CodeParseError || string(list[9].ID) != "null" {
		t.Fatalf("batch reply = %+v", list[9])
	}
	if calls := h.Calls(); len(calls) != 0 {
		t.Fatalf("handler must not be called for protocol errors: %+v", calls)
	}
}

func TestProgressNotifications(t *testing.T) {
	h := &fakeHandler{response: func(_ call, progress func(string)) (mcp.Result, error) {
		if progress == nil {
			return mcp.Result{}, errors.New("nil progress")
		}
		progress("first")
		progress("second")
		return mcp.Result{Text: "done"}, nil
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

	h = &fakeHandler{response: func(_ call, progress func(string)) (mcp.Result, error) {
		progress("ignored")
		return mcp.Result{Text: "quiet"}, nil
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

	h = &fakeHandler{response: func(_ call, progress func(string)) (mcp.Result, error) {
		progress("n")
		return mcp.Result{Text: "numeric"}, nil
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
	h := &fakeHandler{tools: []mcp.Tool{{Name: "only"}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mcp.Serve(ctx, inr, outw, h, info) }()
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
	if err := mcp.Serve(context.Background(), strings.NewReader(""), io.Discard, h, info); err != nil {
		t.Fatalf("empty input err = %v", err)
	}
	var out lockedBuffer
	if err := mcp.Serve(context.Background(), strings.NewReader("\n\n"), &out, h, info); err != nil || out.String() != "" {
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
	err := mcp.Serve(context.Background(), strings.NewReader(line(1, "tools/call", map[string]any{"name": "huge", "arguments": map[string]any{"prompt": huge}})+"\n"), io.Discard, h, info)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized line err = %v", err)
	}

	failure := errors.New("stdin broke")
	err = mcp.Serve(context.Background(), &failingReader{failure}, io.Discard, h, info)
	if !errors.Is(err, failure) {
		t.Fatalf("reader failure err = %v", err)
	}
}

func TestServeReturnsAfterCancelWithCallInFlight(t *testing.T) {
	started := make(chan struct{}, 1)
	h := &fakeHandler{ctxFunc: func(ctx context.Context, _ call, _ func(string)) (mcp.Result, error) {
		started <- struct{}{}
		<-ctx.Done()
		return mcp.Result{}, ctx.Err()
	}}
	var out lockedBuffer
	inr, inw := io.Pipe()
	defer func() { _ = inw.Close() }()
	defer func() { _ = inr.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mcp.Serve(ctx, inr, &out, h, info) }()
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

func startPipes(t *testing.T, h mcp.Handler) *pipeSession {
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
	go func() { p.done <- mcp.Serve(context.Background(), p.inr, p.outw, h, info) }()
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
	h := &fakeHandler{ctxFunc: func(_ context.Context, c call, _ func(string)) (mcp.Result, error) {
		started <- struct{}{}
		<-release
		return mcp.Result{Text: "slow " + c.Name}, nil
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

func TestCancelledNotificationCancelsCallContext(t *testing.T) {
	started := make(chan string, 2)
	h := &fakeHandler{ctxFunc: func(ctx context.Context, c call, _ func(string)) (mcp.Result, error) {
		started <- c.Name
		<-ctx.Done()
		return mcp.Result{}, ctx.Err()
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
	expectError(t, p.next(), mcp.CodeCancelled, "request cancelled")
	if r := p.lines[len(p.lines)-1]; string(r.ID) != "7" {
		t.Fatalf("cancelled reply = %+v, want id 7", r)
	}
	expectError(t, p.next(), mcp.CodeCancelled, "request cancelled")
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
	h := &fakeHandler{ctxFunc: func(ctx context.Context, _ call, _ func(string)) (mcp.Result, error) {
		started <- struct{}{}
		<-ctx.Done()
		return mcp.Result{Text: "partial", IsError: true}, nil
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
	h := &fakeHandler{ctxFunc: func(_ context.Context, _ call, progress func(string)) (mcp.Result, error) {
		progressed <- "working"
		progress("working")
		<-release
		return mcp.Result{Text: "done"}, nil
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
	go func() { done <- mcp.Serve(context.Background(), inr, failingWriter{}, h, info) }()
	if _, err := fmt.Fprintln(inw, line(1, "ping", nil)); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(30 * time.Second)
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

type clientHandler struct {
	tools []mcp.Tool
	call  func(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error)
	calls chan string
}

func (h *clientHandler) Tools() []mcp.Tool {
	return h.tools
}

func (h *clientHandler) Call(ctx context.Context, name string, args json.RawMessage, _ func(string)) (mcp.Result, error) {
	if h.calls != nil {
		h.calls <- name
	}
	return h.call(ctx, name, args)
}

func newConn(t *testing.T, h mcp.Handler) *mcp.Conn {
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
		serveDone <- mcp.Serve(ctx, clientToServerR, serverToClientW, h, mcp.ServerInfo{Name: "fake", Version: "1"})
	}()
	return mcp.NewConn(t.Context(), serverToClientR, clientToServerW, mcp.ServerInfo{Name: "fake", Version: "1"})
}

func TestConnCallErrorResult(t *testing.T) {
	handler := &clientHandler{
		call: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
			return mcp.Result{Text: "the tool failed", IsError: true}, nil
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
		call: func(ctx context.Context, _ string, _ json.RawMessage) (mcp.Result, error) {
			<-ctx.Done()
			close(cancelled)
			return mcp.Result{}, ctx.Err()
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
	timer := time.NewTimer(30 * time.Second)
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
	conn := mcp.NewConn(t.Context(), serverToClientR, clientToServerW, mcp.ServerInfo{Name: "fake", Version: "1"})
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
		call: func(ctx context.Context, _ string, _ json.RawMessage) (mcp.Result, error) {
			close(blocked)
			<-ctx.Done()
			return mcp.Result{}, ctx.Err()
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
	startTimer := time.NewTimer(30 * time.Second)
	defer startTimer.Stop()
	select {
	case <-blocked:
	case <-startTimer.C:
		t.Fatal("the call never started")
	}
	if err := conn.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
	doneTimer := time.NewTimer(30 * time.Second)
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

// meeting lets its callers go once all of them have arrived, which only
// overlapping calls can manage.
type meeting struct {
	wg sync.WaitGroup
}

func newMeeting(n int) *meeting {
	m := &meeting{}
	m.wg.Add(n)
	return m
}

func (m *meeting) attend(ctx context.Context) error {
	m.wg.Done()
	all := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(all)
	}()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case <-all:
		return nil
	case <-ctx.Done():
		return errors.New("the calls did not overlap")
	}
}

type parallelHandler struct {
	*fakeHandler
}

func (parallelHandler) Parallel(name string) bool { return strings.HasPrefix(name, "read") }

type overlappingWriterHandler struct {
	*fakeHandler
}

func (overlappingWriterHandler) Parallel(string) bool { return true }

func (overlappingWriterHandler) ReadOnly(name string) bool { return name == "read" }

func TestServerReportsReadOnlySeparatelyFromOverlap(t *testing.T) {
	handler := overlappingWriterHandler{&fakeHandler{tools: []mcp.Tool{{Name: "read"}, {Name: "ops_task"}}}}
	conn := newConn(t, handler)
	tools, err := conn.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !tools[0].Annotations.ReadOnly || tools[1].Annotations.ReadOnly {
		t.Fatalf("annotations = %+v; want read read-only and ops_task not read-only", tools)
	}
}

func TestServerOverlapsReadsOnly(t *testing.T) {
	reads := newMeeting(2)
	var running atomic.Int32
	handler := parallelHandler{&fakeHandler{
		tools: []mcp.Tool{{Name: "read"}, {Name: "write"}},
		ctxFunc: func(ctx context.Context, c call, _ func(string)) (mcp.Result, error) {
			now := running.Add(1)
			defer running.Add(-1)
			if c.Name == "write" {
				if now != 1 {
					return mcp.Result{}, errors.New("the write overlapped")
				}
				return mcp.Result{Text: "written"}, nil
			}
			return mcp.Result{Text: "read"}, reads.attend(ctx)
		},
	}}
	conn := newConn(t, handler)
	tools, err := conn.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !tools[0].Annotations.ReadOnly || tools[1].Annotations.ReadOnly {
		t.Fatalf("annotations = %+v", tools)
	}
	got := mcpServe(t, handler,
		line(1, "tools/call", map[string]any{"name": "write"}),
		line(2, "tools/call", map[string]any{"name": "read"}),
		line(3, "tools/call", map[string]any{"name": "read"}),
		line(4, "tools/call", map[string]any{"name": "write"}),
	)
	if len(got) != 4 {
		t.Fatalf("replies = %+v", got)
	}
	for _, reply := range got {
		if text := string(reply.Result); !strings.Contains(text, "read") && !strings.Contains(text, "written") || strings.Contains(text, "isError") {
			t.Errorf("reply %s = %s", reply.ID, text)
		}
	}
}

func TestConnCallToolCarriesImages(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	handler := &clientHandler{
		call: func(context.Context, string, json.RawMessage) (mcp.Result, error) {
			return mcp.Result{Text: "shot", Images: []llm.Image{{MediaType: "image/png", Data: buf.Bytes()}}}, nil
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
	result, err := conn.CallTool(t.Context(), "shot", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 1 || result.Images[0].MediaType != "image/png" || !bytes.Equal(result.Images[0].Data, buf.Bytes()) {
		t.Fatalf("images = %+v, want the one image back with its media type and data", result.Images)
	}
}

type rawReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  rawResult       `json:"result"`
}

type rawResult struct {
	Content []rawContent `json:"content"`
}

type rawContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func BenchmarkCallToolTextJoin(b *testing.B) {
	content := make([]rawContent, 8)
	for i := range content {
		content[i] = rawContent{Type: "text", Text: strings.Repeat("x", 512)}
	}
	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()
	conn := mcp.NewConn(context.Background(), serverToClientR, clientToServerW, mcp.ServerInfo{})
	go func() {
		defer func() { _ = serverToClientW.Close() }()
		decoder := json.NewDecoder(clientToServerR)
		encoder := json.NewEncoder(serverToClientW)
		for {
			var req struct {
				ID json.RawMessage `json:"id"`
			}
			if err := decoder.Decode(&req); err != nil {
				return
			}
			reply := rawReply{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  rawResult{Content: content},
			}
			if err := encoder.Encode(reply); err != nil {
				return
			}
		}
	}()
	b.Cleanup(func() {
		if err := conn.Close(); err != nil {
			b.Errorf("close: %v", err)
		}
	})
	b.ReportAllocs()
	for b.Loop() {
		if _, err := conn.CallTool(context.Background(), "join", json.RawMessage(`{}`)); err != nil {
			b.Fatal(err)
		}
	}
}

func TestConnCallToolDropsImageWithInvalidBase64(t *testing.T) {
	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()
	conn := mcp.NewConn(t.Context(), serverToClientR, clientToServerW, mcp.ServerInfo{})
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
		if err := serverToClientW.Close(); err != nil {
			t.Errorf("close server write: %v", err)
		}
	})
	go func() {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.NewDecoder(clientToServerR).Decode(&req); err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		reply := map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{"content": []map[string]any{
				{"type": "image", "mimeType": "image/png", "data": "not base64!"},
			}},
		}
		if err := json.NewEncoder(serverToClientW).Encode(reply); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}()
	result, err := conn.CallTool(t.Context(), "shot", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 0 {
		t.Fatalf("images = %+v, want the undecodable image dropped", result.Images)
	}
}
