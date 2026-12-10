package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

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
	for i := 0; i < 24; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			var got map[string]int
			if err := client.Call(ctx, "echo", map[string]int{"n": i}, &got); err != nil {
				errs <- err
				return
			}
			if got["n"] != i {
				t.Errorf("call %d got %d", i, got["n"])
			}
		}()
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
		pw.Close()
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
		pw.Write([]byte("this is not json\n"))
		pw.Write([]byte(`{"jsonrpc":"2.0","method":"note","params":{"a":1}}` + "\n"))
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
	agent.Close()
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
