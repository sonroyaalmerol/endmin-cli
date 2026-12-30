package external

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

type staleClient struct {
	started chan struct{}
	release chan struct{}
}

func (c *staleClient) Initialize(context.Context) error { return nil }

func (c *staleClient) ListTools(context.Context) ([]mcp.Tool, error) { return nil, nil }

func (c *staleClient) CallTool(context.Context, string, json.RawMessage) (mcp.Result, error) {
	return mcp.Result{}, nil
}

func (c *staleClient) Close() error {
	close(c.started)
	<-c.release
	return nil
}

func (c *staleClient) Alive() bool { return false }

func TestManagerCloseWaitsForStaleClientCleanup(t *testing.T) {
	stale := &staleClient{started: make(chan struct{}), release: make(chan struct{})}
	mgr := NewManager(Config{MCPServers: map[string]ServerConfig{"mock": {Command: "unused"}}})
	mgr.servers["mock"].client = stale
	listDone := make(chan error, 1)
	go func() {
		_, err := mgr.ListTools(context.Background(), "mock")
		listDone <- err
	}()
	select {
	case <-stale.started:
	case <-time.After(30 * time.Second):
		t.Fatal("stale client cleanup never started")
	}
	closed := make(chan error, 1)
	go func() {
		closed <- mgr.Close()
	}()
	select {
	case err := <-closed:
		t.Fatalf("Close returned %v while stale client cleanup was still running", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(stale.release)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close error = %v, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Close did not return after stale client cleanup finished")
	}
	select {
	case err := <-listDone:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("ListTools error = %v, want ErrClosed", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("ListTools did not return after Close")
	}
}
