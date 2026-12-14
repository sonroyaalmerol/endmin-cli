package tui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func TestDecodeMessageChunk(t *testing.T) {
	ev := core.Event{Type: eventMessageChunk, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: "hello"}}}
	got := decode(ev)
	want := textChunkData{Content: contentBlockData{Type: "text", Text: "hello"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decode = %#v, want %#v", got, want)
	}
}

func TestDecodeThoughtChunkPointer(t *testing.T) {
	ev := core.Event{Type: eventThoughtChunk, Data: &agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: "thinking"}}}
	got := decode(ev)
	want := textChunkData{Content: contentBlockData{Type: "text", Text: "thinking"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decode = %#v, want %#v", got, want)
	}
}

func TestDecodeToolCall(t *testing.T) {
	ev := core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{
		ToolCallID: "call-1",
		Title:      "Read main.go",
		Kind:       acp.ToolKindRead,
		Status:     acp.ToolStatusCompleted,
		Content: []acp.ToolCallContent{{
			Type:    "content",
			Content: &acp.ContentBlock{Type: "text", Text: "package main"},
		}},
		Locations: []acp.ToolCallLocation{{Path: "main.go"}},
		RawInput:  json.RawMessage(`{"path":"main.go"}`),
	}}
	got, ok := decode(ev).(toolCallData)
	if !ok {
		t.Fatalf("decode returned %T", decode(ev))
	}
	if got.ToolCallID != "call-1" || got.Title != "Read main.go" || got.Kind != acp.ToolKindRead || got.Status != acp.ToolStatusCompleted {
		t.Fatalf("decode = %#v", got)
	}
	if len(got.Content) != 1 || got.Content[0].Content == nil || got.Content[0].Content.Text != "package main" {
		t.Fatalf("content = %#v", got.Content)
	}
	if len(got.Locations) != 1 || got.Locations[0].Path != "main.go" {
		t.Fatalf("locations = %#v", got.Locations)
	}
	if string(got.RawInput) != `{"path":"main.go"}` {
		t.Fatalf("rawInput = %s", got.RawInput)
	}
}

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

func TestDecodeUsage(t *testing.T) {
	ev := core.Event{Type: eventUsage, Data: acp.UsageUpdate{
		Used: 100,
		Size: 1000,
		Meta: &acp.UsageMeta{PromptTokens: 7, CompletionTokens: 5},
	}}
	got := decode(ev)
	want := usageData{Used: 100, Size: 1000, Meta: &usageMetaData{PromptTokens: 7, CompletionTokens: 5}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decode = %#v, want %#v", got, want)
	}
}

func TestDecodeUIRequest(t *testing.T) {
	ev := core.Event{Type: eventUIRequest, Data: map[string]any{
		"requestId": "ui-1",
		"kind":      "select",
		"title":     "Which stage?",
		"options":   []string{"plan", "execute"},
		"content":   "",
	}}
	got := decode(ev)
	want := uiRequestData{RequestID: "ui-1", Kind: "select", Title: "Which stage?", Options: []string{"plan", "execute"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decode = %#v, want %#v", got, want)
	}
}

func TestDecodeOutputAccepted(t *testing.T) {
	ev := core.Event{Type: eventOutputAccepted, Data: map[string]any{
		"stage":    "research",
		"path":     ".endmin/runs/run-1/research.md",
		"outcome":  "advance",
		"markdown": "# Findings",
	}}
	got := decode(ev)
	want := outputAcceptedData{
		Stage:    "research",
		Path:     ".endmin/runs/run-1/research.md",
		Outcome:  "advance",
		Markdown: "# Findings",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decode = %#v, want %#v", got, want)
	}
}

func TestDecodeOutputAcceptedWithoutMarkdown(t *testing.T) {
	ev := core.Event{Type: eventOutputAccepted, Data: map[string]any{
		"stage":   "research",
		"path":    ".endmin/runs/run-1/research.md",
		"outcome": "advance",
	}}
	got, ok := decode(ev).(outputAcceptedData)
	if !ok {
		t.Fatalf("decode returned %T", decode(ev))
	}
	if got.Stage != "research" || got.Outcome != "advance" || got.Markdown != "" {
		t.Fatalf("decode = %#v", got)
	}
	raw, err := json.Marshal(outputAcceptedData{Stage: "research", Outcome: "advance"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "markdown") {
		t.Fatalf("empty markdown should be omitted: %s", raw)
	}
}

func TestDecodeNilData(t *testing.T) {
	if got := decode(core.Event{Type: eventTurnEnd}); got != nil {
		t.Fatalf("decode = %#v, want nil", got)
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
