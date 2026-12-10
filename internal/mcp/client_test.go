package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/mcp"
)

type clientHandler struct {
	tools   []mcp.Tool
	call    func(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error)
	calls   chan string
	errored chan error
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

func TestConnInitializeListAndCall(t *testing.T) {
	handler := &clientHandler{
		tools: []mcp.Tool{{Name: "workflow_handoff", Description: "hand off", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		call: func(_ context.Context, name string, args json.RawMessage) (mcp.Result, error) {
			return mcp.Result{Text: name + " " + string(args)}, nil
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
