//go:build acpcheck

package acp

import (
	"context"
	"strings"
	"testing"
)

const mutationPanicSuffix = "mutated borrowed buffer"

func TestGuardBorrowedDetectsMutation(t *testing.T) {
	data := []byte(`{"a":1}`)
	done := guardBorrowed("params", data)
	data[1] = 'b'
	assertMutationPanic(t, "acp: params mutated borrowed buffer", done)
}

func TestGuardBorrowedAllowsReadOnlyUse(t *testing.T) {
	data := []byte(`{"a":1}`)
	done := guardBorrowed("params", data)
	if data[1] != '"' {
		t.Fatalf("data = %q", data)
	}
	done()
}

func TestGuardBorrowedNotificationMutation(t *testing.T) {
	line := benchNotificationLine(1 << 10)
	agent := &Agent{handler: ClientHandlers{Update: func(_ context.Context, envelope SessionUpdateEnvelope) {
		envelope.Update.Raw[1] = 'x'
	}}}
	c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{}, notifies: agent.handleNotification}
	assertMutationPanic(t, mutationPanicSuffix, func() {
		c.handleLine(line)
	})
}

func TestGuardBorrowedNotificationReadOnly(t *testing.T) {
	line := benchNotificationLine(1 << 10)
	called := false
	agent := &Agent{handler: ClientHandlers{Update: func(_ context.Context, envelope SessionUpdateEnvelope) {
		called = true
		if envelope.Update.Kind != UpdateAgentMessageChunk {
			t.Fatalf("kind = %q", envelope.Update.Kind)
		}
	}}}
	c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{}, notifies: agent.handleNotification}
	c.handleLine(line)
	if !called {
		t.Fatal("handler not called")
	}
}

func assertMutationPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		recovered := recover()
		if recovered == nil {
			t.Fatalf("expected panic containing %q", want)
		}
		message, ok := recovered.(string)
		if !ok || !strings.Contains(message, want) {
			t.Fatalf("panic = %v, want message containing %q", recovered, want)
		}
	}()
	fn()
}
