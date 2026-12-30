package runs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
)

func TestASessionRecordHoldsWhatTheSessionWasSentSaidAndGotBack(t *testing.T) {
	chunk := func(kind agent.EventType, session, text string) Event {
		return Event{Type: string(kind), SessionID: session, Data: agent.TextChunk{Content: acp.TextBlock(text)}}
	}
	result, err := cbor.Marshal(acp.ToolCallUpdate{ToolCallID: "c1", Title: "read_file", Status: acp.ToolStatusCompleted, Content: []acp.ToolCallContent{{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "package main"}}}})
	must.OK(t, err)
	events := []Event{
		{Type: string(EventUserMessage), SessionID: "old", Data: map[string]string{"text": "typed by the user"}},
		{Type: string(agent.EventPromptSent), SessionID: "old", Data: agent.PromptSent{Text: "Step one: read main.go", Images: 1}},
		chunk(agent.EventThoughtChunk, "old", "private musing"),
		chunk(agent.EventMessageChunk, "old", "Reading "),
		chunk(agent.EventMessageChunk, "old", "it now."),
		{Type: string(agent.EventToolCall), SessionID: "old", Data: acp.ToolCallUpdate{ToolCallID: "c1", Title: "read_file", Status: acp.ToolStatusPending, RawInput: json.RawMessage(`{"path":"main.go"}`)}},
		{Type: string(agent.EventToolCallUpdate), SessionID: "old", Data: acp.ToolCallUpdate{ToolCallID: "c1", Status: acp.ToolStatusInProgress}},
		{Type: string(agent.EventToolCallUpdate), SessionID: "old", Data: cbor.Raw(result)},
		chunk(agent.EventMessageChunk, "other", "another session"),
	}
	record := SessionRecord(events, "old")
	for _, want := range []string{"Step one: read main.go", "[1 images", "Reading it now.", `{"path":"main.go"}`, "read_file completed", "package main"} {
		if !strings.Contains(record, want) {
			t.Fatalf("record lacks %q:\n%s", want, record)
		}
	}
	for _, unwanted := range []string{"typed by the user", "private musing", "another session", "in_progress"} {
		if strings.Contains(record, unwanted) {
			t.Fatalf("record holds %q:\n%s", unwanted, record)
		}
	}
	if strings.Index(record, "Step one") > strings.Index(record, "Reading it now.") || strings.Index(record, "Reading it now.") > strings.Index(record, "package main") {
		t.Fatalf("record is out of order:\n%s", record)
	}
}

func TestARecordOfASessionKeptBeforePromptsWereUsesTheUsersMessages(t *testing.T) {
	record := SessionRecord([]Event{{Type: string(EventUserMessage), SessionID: "old", Data: map[string]string{"text": "fix the bug"}}}, "old")
	if !strings.Contains(record, "fix the bug") {
		t.Fatalf("record = %q, want the user's message", record)
	}
}
