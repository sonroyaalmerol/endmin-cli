package mcp

import (
	"context"
	"encoding/json"
	"testing"
)

func TestEnqueueRefusesCallsOnceStopped(t *testing.T) {
	s := &server{calls: map[string]*pendingCall{}, stopped: true}
	var cancel context.CancelFunc
	s.ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	call := &pendingCall{id: json.RawMessage(`1`), name: "late", args: json.RawMessage(`{}`)}
	s.enqueue(call)
	if call.ctx == nil || call.ctx.Err() == nil {
		t.Fatal("a call enqueued after Serve stopped must be cancelled")
	}
	if len(s.calls) != 0 || len(s.queue) != 0 || s.running != 0 {
		t.Fatalf("calls = %d queue = %d running = %d, want nothing scheduled", len(s.calls), len(s.queue), s.running)
	}
}
