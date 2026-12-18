package app

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func TestDecodePermissionRequest(t *testing.T) {
	ev := core.Event{Type: eventPermissionRequest, Data: agent.PermissionPrompt{
		RequestID: "perm-1",
		SessionID: "session-1",
		ToolCall:  acp.ToolCallUpdate{ToolCallID: "call-1", Title: "Run tests", Kind: acp.ToolKindExecute},
		Options: []acp.PermissionOption{
			{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
			{OptionID: "reject-once", Name: "Reject", Kind: acp.PermissionRejectOnce},
		},
	}}
	got, ok := decode(ev).(permissionPromptData)
	if !ok {
		t.Fatalf("decode returned %T", decode(ev))
	}
	if got.RequestID != "perm-1" || got.ToolCall.Title != "Run tests" {
		t.Fatalf("decode = %#v", got)
	}
	if len(got.Options) != 2 || got.Options[1].Kind != acp.PermissionRejectOnce {
		t.Fatalf("options = %#v", got.Options)
	}
}

func TestDecodeUnknownType(t *testing.T) {
	ev := core.Event{Type: "custom_event", Data: map[string]any{"answer": 42}}
	got := decode(ev)
	raw, ok := got.(rawEventData)
	if !ok {
		t.Fatalf("decode returned %T", got)
	}
	if raw.Type != "custom_event" || raw.Raw == "" {
		t.Fatalf("decode = %#v", raw)
	}
}

func TestDecodeMarshalFailure(t *testing.T) {
	ev := core.Event{Type: eventMessageChunk, Data: make(chan int)}
	raw, ok := decode(ev).(rawEventData)
	if !ok {
		t.Fatalf("decode returned %T", decode(ev))
	}
	if raw.Type != eventMessageChunk || raw.Raw == "" {
		t.Fatalf("decode = %#v", raw)
	}
}
