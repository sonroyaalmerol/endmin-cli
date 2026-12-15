package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
)

var benchSizes = []int{1 << 10, 64 << 10, 1 << 20}

func benchSizeName(size int) string {
	switch size {
	case 1 << 10:
		return "1KiB"
	case 64 << 10:
		return "64KiB"
	case 1 << 20:
		return "1MiB"
	}
	return strconv.Itoa(size)
}

func textPayload(size int) []byte {
	return bytes.Repeat([]byte("a"), size)
}

func benchNotificationLine(size int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"`)
	buf.Write(textPayload(size))
	buf.WriteString(`"}}}}`)
	return buf.Bytes()
}

func benchResponseLine(size int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"jsonrpc":"2.0","id":1,"result":{"content":"`)
	buf.Write(textPayload(size))
	buf.WriteString(`"}}`)
	return buf.Bytes()
}

func benchRequestLine(size int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"jsonrpc":"2.0","id":1,"method":"fs/write_text_file","params":{"sessionId":"session-1","path":"/tmp/a","content":"`)
	buf.Write(textPayload(size))
	buf.WriteString(`"}}`)
	return buf.Bytes()
}

func benchRawParams(size int) json.RawMessage {
	var buf bytes.Buffer
	buf.WriteString(`{"sessionId":"session-1","path":"/tmp/a","content":"`)
	buf.Write(textPayload(size))
	buf.WriteString(`"}`)
	return buf.Bytes()
}

func BenchmarkHandleLineNotification(b *testing.B) {
	for _, size := range benchSizes {
		b.Run(benchSizeName(size), func(b *testing.B) {
			line := benchNotificationLine(size)
			agent := &Agent{handler: ClientHandlers{Update: func(context.Context, SessionUpdateEnvelope) {}}}
			c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{}, notifies: agent.handleNotification}
			b.ReportAllocs()
			b.SetBytes(int64(len(line)))
			for b.Loop() {
				c.handleLine(line)
			}
		})
	}
}

func BenchmarkHandleLineResponse(b *testing.B) {
	for _, size := range benchSizes {
		b.Run(benchSizeName(size), func(b *testing.B) {
			line := benchResponseLine(size)
			ch := make(chan callResult, 1)
			c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{1: ch}}
			b.ReportAllocs()
			b.SetBytes(int64(len(line)))
			for b.Loop() {
				c.mu.Lock()
				c.pending[1] = ch
				c.mu.Unlock()
				c.handleLine(line)
				<-ch
			}
		})
	}
}

func BenchmarkHandleLineRequest(b *testing.B) {
	for _, size := range benchSizes {
		b.Run(benchSizeName(size), func(b *testing.B) {
			line := benchRequestLine(size)
			handled := 0
			c := &Conn{
				ctx:     context.Background(),
				writeCh: make(chan *bytes.Buffer, 1),
				requests: func(_ context.Context, _ string, params json.RawMessage) (any, *RPCError) {
					handled = len(params)
					return struct{}{}, nil
				},
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(line)))
			for b.Loop() {
				c.handleLine(line)
				c.wg.Wait()
				<-c.writeCh
			}
			if handled == 0 {
				b.Fatal("request handler not called")
			}
		})
	}
}

func BenchmarkEncodeEnvelope(b *testing.B) {
	for _, size := range benchSizes {
		rawEnv := outbound{JSONRPC: "2.0", Method: MethodWriteTextFile, Params: benchRawParams(size)}
		warmEnvelopeBuffer(b, rawEnv)
		b.Run("raw/"+benchSizeName(size), func(b *testing.B) {
			benchEncodeEnvelope(b, rawEnv)
		})
		structEnv := outbound{JSONRPC: "2.0", Method: MethodWriteTextFile, Params: WriteTextFileParams{
			SessionID: "session-1",
			Path:      "/tmp/a",
			Content:   string(textPayload(size)),
		}}
		warmEnvelopeBuffer(b, structEnv)
		b.Run("struct/"+benchSizeName(size), func(b *testing.B) {
			benchEncodeEnvelope(b, structEnv)
		})
	}
}

func warmEnvelopeBuffer(b *testing.B, env outbound) {
	b.Helper()
	buf, err := encodeEnvelope(env)
	if err != nil {
		b.Fatal(err)
	}
	releaseBuffer(buf)
}

func benchEncodeEnvelope(b *testing.B, env outbound) {
	buf, err := encodeEnvelope(env)
	if err != nil {
		b.Fatal(err)
	}
	encoded := buf.Len()
	releaseBuffer(buf)
	b.ReportAllocs()
	b.SetBytes(int64(encoded))
	for b.Loop() {
		buf, err := encodeEnvelope(env)
		if err != nil {
			b.Fatal(err)
		}
		releaseBuffer(buf)
	}
}

func BenchmarkRingBufferWrite(b *testing.B) {
	ring := newRingBuffer(stderrLimit)
	payload := textPayload(1 << 10)
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	for b.Loop() {
		if _, err := ring.Write(payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseID(b *testing.B) {
	raw := []byte("123456789")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := parseID(raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkUpdateKind(b *testing.B) {
	updates := map[string][]byte{
		"known":   []byte(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`),
		"escaped": []byte(`{"sessionUpdate":"tool_call_update","title":"a\"b","content":[]}`),
		"nested":  []byte(`{"sessionUpdate":"plan","entries":[{"content":"x","priority":"high"}]}`),
	}
	for name, data := range updates {
		b.Run(name+"/scan", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := updateKind(data); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/decode", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := decodeUpdateKind(data); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestProbeAliasing(t *testing.T) {
	if !probeAliasing() {
		t.Fatal("encoding/json does not alias input in UnmarshalJSON on this toolchain")
	}
	if !aliasesInput() {
		t.Fatal("cached probe says encoding/json copies")
	}
}

func TestRetain(t *testing.T) {
	data := []byte(`{"a":1}`)
	copied := retain(data, false)
	if &copied[0] == &data[0] {
		t.Fatal("retain with alias=false shared the input")
	}
	data[2] = 'b'
	if string(copied) != `{"a":1}` {
		t.Fatalf("copy changed with input: %q", copied)
	}
	aliased := retain(data, true)
	if &aliased[0] != &data[0] {
		t.Fatal("retain with alias=true did not share the input")
	}
	data[5] = '2'
	if string(aliased) != `{"b":2}` {
		t.Fatalf("alias did not observe the mutation: %q", aliased)
	}
}

func TestBorrowedUnmarshalJSON(t *testing.T) {
	line := []byte(`{"params":{"sessionUpdate":"plan"}}`)
	var env inbound
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(env.Params, []byte(`{"sessionUpdate":"plan"}`)) {
		t.Fatalf("params = %q", env.Params)
	}
	update := bytes.Index(line, []byte("plan"))
	line[update] = 'P'
	if !bytes.Contains(env.Params, []byte("Plan")) {
		t.Fatal("borrowed params did not alias the input line")
	}
}

func TestHandleNotificationBorrowsUpdate(t *testing.T) {
	if !probeAliasing() {
		t.Skip("encoding/json copies input on this toolchain")
	}
	line := []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}}}`)
	var env inbound
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err)
	}
	var got SessionUpdateEnvelope
	called := false
	agent := &Agent{handler: ClientHandlers{Update: func(_ context.Context, update SessionUpdateEnvelope) {
		called = true
		got = update
	}}}
	agent.handleNotification(context.Background(), MethodSessionUpdate, json.RawMessage(env.Params))
	if !called {
		t.Fatal("session update handler not called")
	}
	if got.SessionID != "s1" || got.Update.Kind != UpdateAgentMessageChunk {
		t.Fatalf("envelope = %+v", got)
	}
	if len(got.Update.Raw) == 0 {
		t.Fatal("empty raw update")
	}
	pos := bytes.Index(line, []byte(`"hi"`))
	if pos < 0 {
		t.Fatal("text not found in line")
	}
	line[pos+1] = 'H'
	if !bytes.Contains(got.Update.Raw, []byte(`"Hi"`)) {
		t.Fatal("session update raw does not alias the input line")
	}
	if !bytes.Contains(env.Params, []byte(`"Hi"`)) {
		t.Fatal("params do not alias the input line")
	}
}

func TestHandleNotificationCopiesForExternalUnmarshal(t *testing.T) {
	line := []byte(`{"sessionId":"s1","update":{"sessionUpdate":"plan"}}`)
	var envelope SessionUpdateEnvelope
	if err := json.Unmarshal(line, &envelope); err != nil {
		t.Fatal(err)
	}
	pos := bytes.Index(line, []byte("plan"))
	line[pos] = 'P'
	if string(envelope.Update.Raw) != `{"sessionUpdate":"plan"}` {
		t.Fatalf("public SessionUpdate did not copy: %q", envelope.Update.Raw)
	}
}

func TestHandleNotificationInvalidJSON(t *testing.T) {
	called := false
	agent := &Agent{handler: ClientHandlers{Update: func(context.Context, SessionUpdateEnvelope) {
		called = true
	}}}
	agent.handleNotification(context.Background(), MethodSessionUpdate, json.RawMessage(`{`))
	agent.handleNotification(context.Background(), MethodSessionUpdate, json.RawMessage(`{"sessionId":"s1","update":5}`))
	if called {
		t.Fatal("handler called for invalid payload")
	}
	agent.handleNotification(context.Background(), MethodSessionUpdate, json.RawMessage(`{"sessionId":"s1"}`))
	if !called {
		t.Fatal("handler not called when update is absent")
	}
}

func TestParseID(t *testing.T) {
	valid := map[string]int64{
		"0":                    0,
		"1":                    1,
		"01":                   1,
		"123":                  123,
		"-1":                   -1,
		"-42":                  -42,
		"9223372036854775807":  9223372036854775807,
		"-9223372036854775807": -9223372036854775807,
	}
	for raw, want := range valid {
		got, err := parseID([]byte(raw))
		if err != nil {
			t.Fatalf("parseID(%q) error = %v", raw, err)
		}
		if got != want {
			t.Fatalf("parseID(%q) = %d, want %d", raw, got, want)
		}
	}
	invalid := []string{"", "-", "+1", "1.0", "a", `"1"`, "1 ", " 1", "0x10", "9223372036854775808", "-9223372036854775808", "1e3"}
	for _, raw := range invalid {
		if got, err := parseID([]byte(raw)); err == nil {
			t.Fatalf("parseID(%q) = %d, want error", raw, got)
		}
	}
}

func drainBufferPool() {
	bufferPool.mu.Lock()
	bufferPool.free = nil
	bufferPool.retained = 0
	bufferPool.mu.Unlock()
}

func pooledBytes() (int, int) {
	bufferPool.mu.Lock()
	defer bufferPool.mu.Unlock()
	return bufferPool.retained, len(bufferPool.free)
}

func TestBufferPoolRetainedBytesBounded(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	sizes := []int{1 << 20, 3 << 20, 4 << 20}
	for range 64 {
		for _, size := range sizes {
			releaseBuffer(bytes.NewBuffer(make([]byte, 0, size)))
			retained, count := pooledBytes()
			if retained > maxRetainedBytes {
				t.Fatalf("released %d byte buffer: retained = %d bytes, want <= %d", size, retained, maxRetainedBytes)
			}
			if count > maxPooledBuffers {
				t.Fatalf("released %d byte buffer: pooled buffers = %d, want <= %d", size, count, maxPooledBuffers)
			}
		}
	}
	retained, count := pooledBytes()
	if count == 0 {
		t.Fatal("pool retained nothing after releasing large buffers")
	}
	if retained > maxRetainedBytes {
		t.Fatalf("retained = %d bytes, want <= %d", retained, maxRetainedBytes)
	}
}

func TestBufferPoolSkipsOversizedBuffers(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	releaseBuffer(bytes.NewBuffer(make([]byte, 0, maxPooledBuffer+1)))
	if retained, count := pooledBytes(); retained != 0 || count != 0 {
		t.Fatalf("pool retained oversized buffer: %d bytes in %d buffers", retained, count)
	}
}

func TestBufferPoolGetReleasesRetained(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	releaseBuffer(bytes.NewBuffer(make([]byte, 0, 1<<20)))
	before, _ := pooledBytes()
	buf := getBuffer()
	after, count := pooledBytes()
	if before == 0 || after >= before || count != 0 {
		t.Fatalf("retained before = %d, after = %d, count = %d", before, after, count)
	}
	releaseBuffer(buf)
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }

func (nopWriteCloser) Close() error { return nil }

func closeConns(t *testing.T, conns ...*Conn) {
	t.Helper()
	for _, conn := range conns {
		if err := conn.Close(); err != nil {
			t.Errorf("close connection: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, conn := range conns {
		if err := conn.Wait(ctx); err != nil {
			t.Errorf("wait for connection: %v", err)
		}
	}
}

func pair(t *testing.T) (*Conn, *Conn) {
	t.Helper()
	aR, aW := io.Pipe()
	bR, bW := io.Pipe()
	first := NewConn(t.Context(), aR, bW)
	second := NewConn(t.Context(), bR, aW)
	t.Cleanup(func() {
		closeConns(t, first, second)
	})
	return first, second
}

func TestConcurrentCallsCorrelated(t *testing.T) {
	client, server := pair(t)
	server.SetRequestHandler(func(_ context.Context, _ string, params json.RawMessage) (any, *RPCError) {
		return json.RawMessage(params), nil
	})
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 24 {
		wg.Go(func() {
			var got map[string]int
			if err := client.Call(ctx, "echo", map[string]int{"n": i}, &got); err != nil {
				errs <- err
				return
			}
			if got["n"] != i {
				t.Errorf("call %d got %d", i, got["n"])
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("call failed: %v", err)
	}
}

func TestAgentRequestDuringPendingPrompt(t *testing.T) {
	client, agent := pair(t)
	agent.SetRequestHandler(func(ctx context.Context, method string, _ json.RawMessage) (any, *RPCError) {
		if method != "session/prompt" {
			return struct{}{}, nil
		}
		var response PermissionResponse
		if err := agent.Call(ctx, MethodRequestPermission, PermissionRequest{SessionID: "s1"}, &response); err != nil {
			return nil, errorf(CodeInternalError, "%s", err.Error())
		}
		return PromptResult{StopReason: StopEndTurn}, nil
	})
	client.SetRequestHandler(func(_ context.Context, method string, _ json.RawMessage) (any, *RPCError) {
		if method != MethodRequestPermission {
			return nil, errorf(CodeMethodNotFound, "unexpected %s", method)
		}
		return PermissionResponse{Outcome: Selected("allow-once")}, nil
	})
	var result PromptResult
	if err := client.Call(context.Background(), "session/prompt", PromptParams{SessionID: "s1"}, &result); err != nil {
		t.Fatal(err)
	}
	if result.StopReason != StopEndTurn {
		t.Fatalf("stop reason = %q", result.StopReason)
	}
}

func TestMalformedLineSurvives(t *testing.T) {
	pr, pw := io.Pipe()
	conn := NewConn(t.Context(), pr, nopWriteCloser{})
	t.Cleanup(func() {
		_ = pw.Close()
		closeConns(t, conn)
	})
	errs := make(chan error, 4)
	conn.OnError(func(err error) {
		errs <- err
	})
	notes := make(chan json.RawMessage, 1)
	conn.SetNotificationHandler(func(_ context.Context, method string, params json.RawMessage) {
		if method == "note" {
			notes <- params
		}
	})
	go func() {
		_, _ = pw.Write([]byte("this is not json\n"))
		_, _ = pw.Write([]byte(`{"jsonrpc":"2.0","method":"note","params":{"a":1}}` + "\n"))
	}()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case err := <-errs:
		if err == nil {
			t.Fatal("expected parse error")
		}
	case <-timer.C:
		t.Fatal("no error reported")
	}
	select {
	case params := <-notes:
		if string(params) != `{"a":1}` {
			t.Fatalf("params = %s", params)
		}
	case <-timer.C:
		t.Fatal("notification not delivered after malformed line")
	}
}

func TestEOFClosesPendingCalls(t *testing.T) {
	client, agent := pair(t)
	arrived := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	agent.SetRequestHandler(func(context.Context, string, json.RawMessage) (any, *RPCError) {
		close(arrived)
		<-release
		return struct{}{}, nil
	})
	errCh := make(chan error, 1)
	go func() {
		errCh <- client.Call(context.Background(), "slow", nil, nil)
	}()
	arrivalTimer := time.NewTimer(2 * time.Second)
	defer arrivalTimer.Stop()
	select {
	case <-arrived:
	case <-arrivalTimer.C:
		t.Fatal("handler did not receive request")
	}
	_ = agent.Close()
	closeTimer := time.NewTimer(2 * time.Second)
	defer closeTimer.Stop()
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("error = %v, want ErrClosed", err)
		}
	case <-closeTimer.C:
		t.Fatal("pending call not failed on EOF")
	}
}

func TestContextCancelRemovesPending(t *testing.T) {
	client, server := pair(t)
	arrived := make(chan struct{})
	release := make(chan struct{})
	server.SetRequestHandler(func(context.Context, string, json.RawMessage) (any, *RPCError) {
		close(arrived)
		<-release
		return struct{}{}, nil
	})
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- client.Call(ctx, "wait", nil, nil)
	}()
	arrivalTimer := time.NewTimer(2 * time.Second)
	defer arrivalTimer.Stop()
	select {
	case <-arrived:
	case <-arrivalTimer.C:
		t.Fatal("handler did not receive request")
	}
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	client.mu.Lock()
	n := len(client.pending)
	client.mu.Unlock()
	if n != 0 {
		t.Fatalf("pending entries remain: %d", n)
	}
}

func TestUnknownSessionUpdatePreserved(t *testing.T) {
	raw := []byte(`{"sessionUpdate":"future_update","payload":{"x":1}}`)
	var update SessionUpdate
	if err := json.Unmarshal(raw, &update); err != nil {
		t.Fatal(err)
	}
	if update.Kind != "future_update" {
		t.Fatalf("kind = %q", update.Kind)
	}
	if string(update.Raw) != string(raw) {
		t.Fatalf("raw = %s", update.Raw)
	}
	if _, ok := update.AgentMessageChunk(); ok {
		t.Fatal("unknown update decoded as message chunk")
	}
	var message SessionUpdate
	if err := json.Unmarshal([]byte(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`), &message); err != nil {
		t.Fatal(err)
	}
	chunk, ok := message.AgentMessageChunk()
	if !ok || chunk.Content.Text != "hi" {
		t.Fatalf("chunk = %+v ok=%v", chunk, ok)
	}
}

func TestRPCErrorResponse(t *testing.T) {
	client, server := pair(t)
	server.SetRequestHandler(func(context.Context, string, json.RawMessage) (any, *RPCError) {
		return nil, errorf(CodeInvalidParams, "bad %s", "value")
	})
	err := client.Call(context.Background(), "x", nil, nil)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v", err)
	}
	if rpcErr.Code != CodeInvalidParams || rpcErr.Message != "bad value" {
		t.Fatalf("rpc error = %+v", rpcErr)
	}
}

func TestConnWaitHonoursContext(t *testing.T) {
	pr, pw := io.Pipe()
	conn := NewConn(t.Context(), pr, nopWriteCloser{})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := conn.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait error = %v, want deadline exceeded", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Wait(t.Context()); err != nil {
		t.Fatalf("Wait after close = %v", err)
	}
}

func encodeEnvelopeWithEncoder(env outbound) (*bytes.Buffer, error) {
	buf := new(bytes.Buffer)
	if err := json.NewEncoder(buf).Encode(env); err != nil {
		return nil, err
	}
	return buf, nil
}

func decodeEnvelope(t *testing.T, buf *bytes.Buffer) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %q: %v", buf.Bytes(), err)
	}
	return value
}

func TestEncodeEnvelopeRawMatchesEncoder(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	cases := []struct {
		name string
		env  outbound
	}{
		{
			name: "raw params",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"sessionId":"s1","prompt":[{"type":"text","text":"hi"}]}`)},
		},
		{
			name: "raw params whitespace",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage(" 2 "), Method: MethodSessionPrompt, Params: json.RawMessage(" {\n \"a\" : [ 1 , 2 ] , \"b\" : { \"c\" : null } } ")},
		},
		{
			name: "raw params html",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage(`"id<&>"`), Method: MethodSessionPrompt, Params: json.RawMessage(`{"text":"<script>&amp;</script>","tag":"<b>"}`)},
		},
		{
			name: "raw params unicode",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("3"), Method: MethodSessionUpdate, Params: json.RawMessage(`{"text":"héllo 日本語 \u2028 \u2029","emoji":"😀"}`)},
		},
		{
			name: "raw params null",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("4"), Method: MethodSessionCancel, Params: json.RawMessage("null")},
		},
		{
			name: "raw params scalar",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("5"), Method: MethodSessionCancel, Params: json.RawMessage(`"just a string"`)},
		},
		{
			name: "raw result",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("6"), Result: json.RawMessage(`{"stopReason":"end_turn"}`)},
		},
		{
			name: "raw params and result",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("7"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"a":1}`), Result: json.RawMessage(`[1,2,3]`)},
		},
		{
			name: "notification without id",
			env:  outbound{JSONRPC: "2.0", Method: MethodSessionUpdate, Params: json.RawMessage(`{"sessionId":"s1","update":{"sessionUpdate":"plan"}}`)},
		},
		{
			name: "id null",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("null"), Method: MethodSessionPrompt, Params: json.RawMessage(`{}`)},
		},
		{
			name: "method unicode",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("8"), Method: "custom/méthod/日本語", Params: json.RawMessage(`{}`)},
		},
		{
			name: "method escaped",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("9"), Method: "custom/\"quoted\"/back\\slash\nnew\ttab\x01ctl<> &", Params: json.RawMessage(`{}`)},
		},
		{
			name: "method invalid utf8",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("10"), Method: "custom/\xff\xfe", Params: json.RawMessage(`{}`)},
		},
		{
			name: "method line separators",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("11"), Method: "custom/\u2028\u2029", Params: json.RawMessage(`{}`)},
		},
		{
			name: "struct params use encoder",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("12"), Method: MethodSessionPrompt, Params: PromptParams{SessionID: "s1", Prompt: []ContentBlock{TextBlock("<hi>")}}},
		},
		{
			name: "error keeps encoder",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("13"), Params: json.RawMessage(`{"a":1}`), Error: errorf(CodeInternalError, "boom")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, gotErr := encodeEnvelope(tc.env)
			want, wantErr := encodeEnvelopeWithEncoder(tc.env)
			if (gotErr == nil) != (wantErr == nil) {
				t.Fatalf("error mismatch: fast=%v encoder=%v", gotErr, wantErr)
			}
			if gotErr != nil {
				return
			}
			defer releaseBuffer(got)
			if !bytes.HasSuffix(got.Bytes(), []byte("}\n")) {
				t.Fatalf("missing trailing newline in %q", got.Bytes())
			}
			fast := decodeEnvelope(t, got)
			slow := decodeEnvelope(t, want)
			if !reflect.DeepEqual(fast, slow) {
				t.Fatalf("semantic mismatch:\nfast  = %#v\nslow  = %#v\nbytes = %q", fast, slow, got.Bytes())
			}
		})
	}
}

func TestEncodeEnvelopeInvalidRawErrors(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	cases := []outbound{
		{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"a":`)},
		{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"a":1}x`)},
		{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"a":01}`)},
		{JSONRPC: "2.0", ID: json.RawMessage("2"), Result: json.RawMessage(`[1,]`)},
		{JSONRPC: "2.0", ID: json.RawMessage("not json"), Method: MethodSessionPrompt, Params: json.RawMessage(`{}`)},
	}
	for i, env := range cases {
		if buf, err := encodeEnvelope(env); err == nil {
			releaseBuffer(buf)
			t.Fatalf("case %d: expected error", i)
		}
	}
}

func FuzzEncodeEnvelopeRawMatchesEncoder(f *testing.F) {
	drainBufferPool()
	f.Cleanup(drainBufferPool)
	seeds := []string{
		`{}`,
		`null`,
		`[1,2,3]`,
		`"text"`,
		`true`,
		`{"nested":{"x":[true,false,null]},"n":-1.5e3}`,
		` {"a" : 1 } `,
		`{"html":"<a>&</a>"}`,
		`{"text":"héllo 日本語 \u2028 \u2029"}`,
		`{"a":1}x`,
		`{"a":`,
		`{"a":01}`,
	}
	for _, seed := range seeds {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		env := outbound{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(data)}
		got, gotErr := encodeEnvelope(env)
		want, wantErr := encodeEnvelopeWithEncoder(env)
		if (gotErr == nil) != (wantErr == nil) {
			t.Fatalf("error mismatch for %q: fast=%v encoder=%v", data, gotErr, wantErr)
		}
		if gotErr != nil {
			return
		}
		defer releaseBuffer(got)
		fast := decodeEnvelope(t, got)
		slow := decodeEnvelope(t, want)
		if !reflect.DeepEqual(fast, slow) {
			t.Fatalf("semantic mismatch for %q:\nfast  = %#v\nslow  = %#v", data, fast, slow)
		}
	})
}

func TestRingBufferKeepsTail(t *testing.T) {
	ring := newRingBuffer(8)
	_, _ = ring.Write([]byte("abcdef"))
	_, _ = ring.Write([]byte("ghij"))
	if ring.String() != "cdefghij" {
		t.Fatalf("ring = %q", ring.String())
	}
}

func TestArgvHonoursRawArgs(t *testing.T) {
	raw := Config{
		RawArgs: true,
		Args:    []string{"--stdio", "--profile", "fast"},
		AddDirs: []string{"/tmp/one"},
		Agent:   "endmin",
		LogFile: "/tmp/one.log",
	}
	if got := strings.Join(raw.argv(), " "); got != "--stdio --profile fast" {
		t.Fatalf("raw argv = %q, want the args verbatim", got)
	}
	flagged := Config{
		Args:    []string{"--stdio"},
		AddDirs: []string{"/tmp/one"},
		Agent:   "endmin",
	}
	if got := strings.Join(flagged.argv(), " "); got != "acp --add-dir /tmp/one --agent endmin --stdio" {
		t.Fatalf("argv = %q, want the agy flags then the args", got)
	}
}

func TestRingBufferContents(t *testing.T) {
	cases := []struct {
		name   string
		max    int
		writes []string
		want   string
	}{
		{name: "empty", max: 8, want: ""},
		{name: "under capacity", max: 8, writes: []string{"ab", "cde"}, want: "abcde"},
		{name: "exact capacity", max: 8, writes: []string{"abcd", "efgh"}, want: "abcdefgh"},
		{name: "exact then overflow", max: 8, writes: []string{"abcdefgh", "ij"}, want: "cdefghij"},
		{name: "wraparound", max: 5, writes: []string{"ab", "cd", "ef"}, want: "bcdef"},
		{name: "many small writes", max: 5, writes: []string{"a", "b", "c", "d", "e", "f", "g"}, want: "cdefg"},
		{name: "single oversized write", max: 4, writes: []string{"abcdefg"}, want: "defg"},
		{name: "multiple oversized writes", max: 4, writes: []string{"abcdefg", "hijkl"}, want: "ijkl"},
		{name: "empty write", max: 4, writes: []string{"abc", "", "de"}, want: "bcde"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			ring := newRingBuffer(testCase.max)
			for _, write := range testCase.writes {
				n, err := ring.Write([]byte(write))
				if err != nil {
					t.Fatalf("write %q error = %v", write, err)
				}
				if n != len(write) {
					t.Fatalf("write %q returned %d, want %d", write, n, len(write))
				}
			}
			if got := ring.String(); got != testCase.want {
				t.Fatalf("string = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestRingBufferDefaultLimit(t *testing.T) {
	ring := newRingBuffer(0)
	_, _ = ring.Write([]byte("boom"))
	if ring.String() != "boom" {
		t.Fatalf("string = %q", ring.String())
	}
	if len(ring.buf) != stderrLimit {
		t.Fatalf("buffer length = %d, want %d", len(ring.buf), stderrLimit)
	}
}

var updateKindSeeds = []string{
	`{}`,
	`{"sessionUpdate":"agent_message_chunk"}`,
	`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`,
	`{"sessionUpdate":"tool_call","title":"a\"b","rawInput":{"path":"x\\y"}}`,
	`{"sessionUpdate":"plan","entries":[{"content":"[x]","priority":"high"}],"n":-1.5e3}`,
	`{"sessionUpdate":"usage_update","used":0,"size":1048576}`,
	`{"sessionId":"s1","sessionUpdate":"custom_kind"}`,
	`{"sessionUpdate":"a","sessionUpdate":"b"}`,
	`{"sessionUpdate":"a","SESSIONUPDATE":"b"}`,
	`{"sessionupdate":"a"}`,
	`{"SESSIONUPDATE":"b"}`,
	`{"SessionUpdate":"c"}`,
	`{"s\u0065ssionUpdate":"escaped-key"}`,
	`{"sessionUpdate":"agent_message_chunk","sessionUpdate":"plan"}`,
	`{"sessionUpdate":null}`,
	`{"sessionUpdate":"a","sessionUpdate":null}`,
	`{"sessionUpdate":null,"sessionUpdate":"b"}`,
	`{"sessionUpdate":5}`,
	`{"sessionUpdate":{"nested":true}}`,
	`{"sessionUpdate":["a","b"]}`,
	`{"other":[1,{"deep":["x"]}],"sessionUpdate":"agent_thought_chunk"}`,
	`{"sessionUpdate":"end\u0022quote"}`,
	`{"sessionUpdate":"\u0061gent_message_chunk"}`,
	` {"sessionUpdate" : "spaced" } `,
	`{"a":1,"b":[true,false,null],"sessionUpdate":"tool_call_update"}`,
	`{"sessionUpdate":"","x":"y"}`,
	`{"sessionUpdate":"agent_message_chunk"} `,
}

var invalidUpdateJSON = []string{
	`{"sessionUpdate":"a"}x`,
	`{"sessionUpdate":"a",}`,
	`{"sessionUpdate":tru}`,
	`{"a":[1,]}`,
	`{"sessionUpdate":"a"`,
	`{"a":"` + "\x01" + `"}`,
	`{"a":01}`,
}

func FuzzUpdateKind(f *testing.F) {
	for _, seed := range updateKindSeeds {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if !json.Valid(data) {
			return
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return
		}
		want, wantErr := decodeUpdateKind(trimmed)
		got, gotErr := updateKind(trimmed)
		if (gotErr == nil) != (wantErr == nil) {
			t.Fatalf("error mismatch for %q: scan=%v decode=%v", trimmed, gotErr, wantErr)
		}
		if got != want {
			t.Fatalf("kind mismatch for %q: scan=%q decode=%q", trimmed, got, want)
		}
	})
}

func FuzzSessionUpdateUnmarshal(f *testing.F) {
	for _, seed := range updateKindSeeds {
		f.Add([]byte(seed))
	}
	for _, seed := range invalidUpdateJSON {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var update SessionUpdate
		gotErr := update.UnmarshalJSON(data)
		kind, wantErr := decodeUpdateKind(data)
		if (gotErr == nil) != (wantErr == nil) {
			t.Fatalf("error mismatch for %q: unmarshal=%v decode=%v", data, gotErr, wantErr)
		}
		if gotErr != nil {
			return
		}
		if update.Kind != kind {
			t.Fatalf("kind mismatch for %q: unmarshal=%q decode=%q", data, update.Kind, kind)
		}
		if !bytes.Equal(update.Raw, data) {
			t.Fatalf("raw mismatch for %q: %q", data, update.Raw)
		}
	})
}

func TestSessionUpdateUnmarshalRejectsInvalidJSON(t *testing.T) {
	for _, input := range invalidUpdateJSON {
		var update SessionUpdate
		if err := update.UnmarshalJSON([]byte(input)); err == nil {
			t.Fatalf("UnmarshalJSON(%q) = %q, want error", input, update.Kind)
		}
	}
}

func TestSessionUpdateUnmarshalAllocs(t *testing.T) {
	skipUnderRace(t)
	data := []byte(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`)
	reused := SessionUpdate{Raw: make([]byte, 0, len(data))}
	allocs := testing.AllocsPerRun(100, func() {
		if err := reused.UnmarshalJSON(data); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("UnmarshalJSON with spare capacity allocations = %v, want 0", allocs)
	}
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var update SessionUpdate
			if err := update.UnmarshalJSON(data); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := result.AllocsPerOp(); got != 1 {
		t.Fatalf("UnmarshalJSON allocations = %d per op, want 1 (Raw copy)", got)
	}
	if got, want := result.AllocedBytesPerOp(), int64(len(data))+64; got > want {
		t.Fatalf("UnmarshalJSON allocated %d bytes per op, want <= %d", got, want)
	}
}

func aliasedBytes(line, part []byte) bool {
	if len(line) == 0 || len(part) == 0 {
		return false
	}
	start := uintptr(unsafe.Pointer(unsafe.SliceData(line)))
	end := start + uintptr(len(line))
	pos := uintptr(unsafe.Pointer(unsafe.SliceData(part)))
	return pos >= start && pos+uintptr(len(part)) <= end
}

func skipUnderRace(t *testing.T) {
	t.Helper()
	if base.RaceEnabled {
		t.Skip("sync.Pool is unreliable under -race")
	}
}

func bestAllocsPerRun(runs, attempts int, f func()) float64 {
	procs := runtime.GOMAXPROCS(0)
	defer runtime.GOMAXPROCS(procs)
	best := testing.AllocsPerRun(runs, f)
	for i := 1; i < attempts; i++ {
		if got := testing.AllocsPerRun(runs, f); got < best {
			best = got
		}
	}
	return best
}

func TestZeroCopyInboundNotification(t *testing.T) {
	skipUnderRace(t)
	line := benchNotificationLine(1 << 20)
	var delivered SessionUpdateEnvelope
	agent := &Agent{handler: ClientHandlers{Update: func(_ context.Context, envelope SessionUpdateEnvelope) {
		delivered = envelope
	}}}
	c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{}, notifies: agent.handleNotification}
	for range 10 {
		delivered = SessionUpdateEnvelope{}
		c.handleLine(line)
		if len(delivered.Update.Raw) == 0 {
			t.Fatal("update not delivered")
		}
		if !aliasedBytes(line, delivered.Update.Raw) {
			t.Fatal("session update raw does not alias the inbound line")
		}
	}
	allocs := bestAllocsPerRun(20, 3, func() {
		c.handleLine(line)
	})
	if allocs > 8 {
		t.Fatalf("notification handleLine allocations = %v per op, want <= 8", allocs)
	}
}

func TestZeroCopyInboundResponse(t *testing.T) {
	skipUnderRace(t)
	line := benchResponseLine(1 << 20)
	ch := make(chan callResult, 1)
	c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{1: ch}}
	c.handleLine(line)
	delivered := <-ch
	if delivered.err != nil {
		t.Fatal(delivered.err)
	}
	for range 10 {
		c.mu.Lock()
		c.pending[1] = ch
		c.mu.Unlock()
		c.handleLine(line)
		result := <-ch
		if result.err != nil {
			t.Fatal(result.err)
		}
		if !aliasedBytes(line, result.result) {
			t.Fatal("response result does not alias the inbound line")
		}
	}
	allocs := bestAllocsPerRun(20, 3, func() {
		c.mu.Lock()
		c.pending[1] = ch
		c.mu.Unlock()
		c.handleLine(line)
		<-ch
	})
	if allocs > 4 {
		t.Fatalf("response handleLine allocations = %v per op, want <= 4", allocs)
	}
}

func TestZeroCopyInboundRequest(t *testing.T) {
	skipUnderRace(t)
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	line := benchRequestLine(1 << 20)
	var delivered json.RawMessage
	c := &Conn{
		ctx:     context.Background(),
		writeCh: make(chan *bytes.Buffer, 1),
		requests: func(_ context.Context, _ string, params json.RawMessage) (any, *RPCError) {
			delivered = params
			return struct{}{}, nil
		},
	}
	t.Cleanup(func() {
		for {
			select {
			case buf := <-c.writeCh:
				releaseBuffer(buf)
			default:
				return
			}
		}
	})
	for range 10 {
		delivered = nil
		c.handleLine(line)
		c.wg.Wait()
		releaseBuffer(<-c.writeCh)
		if !aliasedBytes(line, delivered) {
			t.Fatal("request params do not alias the inbound line")
		}
	}
	allocs := bestAllocsPerRun(20, 3, func() {
		c.handleLine(line)
		c.wg.Wait()
		releaseBuffer(<-c.writeCh)
	})
	if allocs > 12 {
		t.Fatalf("request handleLine allocations = %v per op, want <= 12", allocs)
	}
}

func TestZeroCopyEncodeEnvelope(t *testing.T) {
	skipUnderRace(t)
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	env := outbound{JSONRPC: "2.0", Method: MethodWriteTextFile, Params: benchRawParams(1 << 20)}
	buf, err := encodeEnvelope(env)
	if err != nil {
		t.Fatal(err)
	}
	encoded := buf.Len()
	pooled := buf
	capacity := buf.Cap()
	releaseBuffer(buf)
	if retained, _ := pooledBytes(); retained == 0 {
		t.Fatal("encode buffer was not retained by the pool")
	}
	for range 10 {
		next, err := encodeEnvelope(env)
		if err != nil {
			t.Fatal(err)
		}
		if next != pooled {
			t.Fatal("encodeEnvelope did not reuse the pooled buffer")
		}
		if next.Cap() != capacity {
			t.Fatalf("encode buffer capacity = %d, want %d", next.Cap(), capacity)
		}
		if next.Len() != encoded {
			t.Fatalf("encoded length = %d, want %d", next.Len(), encoded)
		}
		releaseBuffer(next)
	}
	allocs := bestAllocsPerRun(100, 3, func() {
		buf, err := encodeEnvelope(env)
		if err != nil {
			t.Fatal(err)
		}
		releaseBuffer(buf)
	})
	if allocs != 0 {
		t.Fatalf("encodeEnvelope allocations = %v per op, want 0", allocs)
	}
}

func TestRingBufferWriteZeroAllocs(t *testing.T) {
	skipUnderRace(t)
	ring := newRingBuffer(stderrLimit)
	payload := textPayload(1 << 10)
	if _, err := ring.Write(payload); err != nil {
		t.Fatal(err)
	}
	data := unsafe.SliceData(ring.buf)
	for range 100 {
		if _, err := ring.Write(payload); err != nil {
			t.Fatal(err)
		}
	}
	if unsafe.SliceData(ring.buf) != data {
		t.Fatal("ring buffer reallocated during writes")
	}
	if len(ring.buf) != stderrLimit || cap(ring.buf) != stderrLimit {
		t.Fatalf("ring buffer len/cap = %d/%d, want %d", len(ring.buf), cap(ring.buf), stderrLimit)
	}
	allocs := bestAllocsPerRun(100, 3, func() {
		if _, err := ring.Write(payload); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("ringBuffer.Write allocations = %v, want 0", allocs)
	}
}

func TestUpdateKindZeroAllocs(t *testing.T) {
	skipUnderRace(t)
	updates := [][]byte{
		[]byte(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`),
		[]byte(`{"sessionUpdate":"tool_call_update","title":"a\"b","status":"completed"}`),
		[]byte(`{"sessionUpdate":"plan","entries":[{"content":"x","priority":"high"}]}`),
	}
	for _, update := range updates {
		kind, err := updateKind(update)
		if err != nil {
			t.Fatal(err)
		}
		data := unsafe.StringData(kind)
		for range 10 {
			got, err := updateKind(update)
			if err != nil {
				t.Fatal(err)
			}
			if unsafe.StringData(got) != data {
				t.Fatalf("updateKind(%q) allocated a new kind string", update)
			}
		}
		allocs := bestAllocsPerRun(100, 3, func() {
			if _, err := updateKind(update); err != nil {
				t.Fatal(err)
			}
		})
		if allocs != 0 {
			t.Fatalf("updateKind(%q) allocations = %v, want 0", update, allocs)
		}
	}
}

func TestMethodDecodeZeroAllocs(t *testing.T) {
	skipUnderRace(t)
	line := []byte(`{"method":"session/update"}`)
	var env inbound
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err)
	}
	data := unsafe.StringData(string(env.Method))
	for range 10 {
		if err := json.Unmarshal(line, &env); err != nil {
			t.Fatal(err)
		}
		if string(env.Method) != MethodSessionUpdate {
			t.Fatalf("method = %q", env.Method)
		}
		if unsafe.StringData(string(env.Method)) != data {
			t.Fatal("known method decode allocated a new method string")
		}
	}
	allocs := bestAllocsPerRun(100, 3, func() {
		if err := json.Unmarshal(line, &env); err != nil {
			t.Fatal(err)
		}
		if string(env.Method) != MethodSessionUpdate {
			t.Fatalf("method = %q", env.Method)
		}
	})
	if allocs != 0 {
		t.Fatalf("known method decode allocations = %v, want 0", allocs)
	}
}

func TestMethodDecodeFallback(t *testing.T) {
	line := []byte(`{"method":"s\u0065ssion/update"}`)
	var env inbound
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err)
	}
	if string(env.Method) != MethodSessionUpdate {
		t.Fatalf("method = %q", env.Method)
	}
	var unknown inbound
	if err := json.Unmarshal([]byte(`{"method":"custom/method"}`), &unknown); err != nil {
		t.Fatal(err)
	}
	if string(unknown.Method) != "custom/method" {
		t.Fatalf("method = %q", unknown.Method)
	}
	if !bytes.Equal(unknown.Params, nil) {
		t.Fatalf("params = %q", unknown.Params)
	}
}
