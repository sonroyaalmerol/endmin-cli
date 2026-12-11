package webui

import (
	"encoding/json"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func TestDecodeTextChunkValue(t *testing.T) {
	ev := core.Event{Type: eventMessageChunk, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: "hello"}}}
	got, ok := decodeEvent(ev).(textChunkData)
	if !ok {
		t.Fatalf("decodeEvent returned %T, want textChunkData", decodeEvent(ev))
	}
	if got.Content.Text != "hello" {
		t.Fatalf("text = %q, want hello", got.Content.Text)
	}
}

func TestDecodeTextChunkPointer(t *testing.T) {
	ev := core.Event{Type: eventThoughtChunk, Data: &agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: "thinking"}}}
	got, ok := decodeEvent(ev).(textChunkData)
	if !ok {
		t.Fatalf("decodeEvent returned %T, want textChunkData", decodeEvent(ev))
	}
	if got.Content.Text != "thinking" {
		t.Fatalf("text = %q, want thinking", got.Content.Text)
	}
}

func TestDecodeToolCallUpdate(t *testing.T) {
	old := "a\n"
	ev := core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{
		ToolCallID: "call-1",
		Kind:       acp.ToolKindEdit,
		Status:     acp.ToolStatusCompleted,
		Content:    []acp.ToolCallContent{{Type: "diff", Path: "a.go", OldText: &old, NewText: "b\n"}},
		Locations:  []acp.ToolCallLocation{{Path: "a.go"}},
	}}
	got, ok := decodeEvent(ev).(toolCallData)
	if !ok {
		t.Fatalf("decodeEvent returned %T, want toolCallData", decodeEvent(ev))
	}
	if got.ToolCallID != "call-1" || got.Kind != acp.ToolKindEdit || got.Status != acp.ToolStatusCompleted {
		t.Fatalf("unexpected tool call %+v", got)
	}
	if len(got.Content) != 1 || got.Content[0].OldText == nil || *got.Content[0].OldText != old {
		t.Fatalf("unexpected content %+v", got.Content)
	}
	if len(got.Locations) != 1 || got.Locations[0].Path != "a.go" {
		t.Fatalf("unexpected locations %+v", got.Locations)
	}
}

func TestDecodePermissionRequestPointer(t *testing.T) {
	ev := core.Event{Type: eventPermissionRequest, Data: &agent.PermissionPrompt{
		RequestID: "perm-1",
		SessionID: "sess-1",
		ToolCall:  acp.ToolCallUpdate{ToolCallID: "call-1", Kind: acp.ToolKindExecute, Title: "run tests"},
		Options:   []acp.PermissionOption{{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce}},
	}}
	got, ok := decodeEvent(ev).(permissionPromptData)
	if !ok {
		t.Fatalf("decodeEvent returned %T, want permissionPromptData", decodeEvent(ev))
	}
	if got.RequestID != "perm-1" || len(got.Options) != 1 || got.Options[0].OptionID != "allow-once" {
		t.Fatalf("unexpected prompt %+v", got)
	}
	if got.ToolCall.Title != "run tests" {
		t.Fatalf("unexpected tool call %+v", got.ToolCall)
	}
}

func TestDecodeUsage(t *testing.T) {
	ev := core.Event{Type: eventUsage, Data: acp.UsageUpdate{Used: 100, Size: 1000, Meta: &acp.UsageMeta{PromptTokens: 7, CompletionTokens: 5}}}
	got, ok := decodeEvent(ev).(usageData)
	if !ok {
		t.Fatalf("decodeEvent returned %T, want usageData", decodeEvent(ev))
	}
	if got.Used != 100 || got.Size != 1000 || got.Meta == nil || got.Meta.PromptTokens != 7 || got.Meta.CompletionTokens != 5 {
		t.Fatalf("unexpected usage %+v", got)
	}
}

func TestDecodeUnknownType(t *testing.T) {
	ev := core.Event{Type: "custom_event", Data: map[string]any{"answer": float64(42)}}
	got, ok := decodeEvent(ev).(rawEventData)
	if !ok {
		t.Fatalf("decodeEvent returned %T, want rawEventData", decodeEvent(ev))
	}
	if got.Type != "custom_event" || got.Raw == "" {
		t.Fatalf("unexpected raw event %+v", got)
	}
}

func TestDecodeNilData(t *testing.T) {
	if got := decodeEvent(core.Event{Type: eventTurnStart}); got != nil {
		t.Fatalf("decodeEvent returned %+v, want nil", got)
	}
}

func TestDecodeSessionStart(t *testing.T) {
	ev := core.Event{Type: eventSessionStart, Data: map[string]any{"stage": 0, "name": "research", "live": true}}
	got, ok := decodeEvent(ev).(sessionStartData)
	if !ok {
		t.Fatalf("decodeEvent returned %T, want sessionStartData", decodeEvent(ev))
	}
	if got.Stage != 0 || got.Name != "research" || !got.Live {
		t.Fatalf("unexpected session start %+v", got)
	}
}

func TestDecodeSessionUpdate(t *testing.T) {
	ev := core.Event{Type: eventSessionUpdate, Data: agent.SessionUpdateData{
		Kind:   "config_option_update",
		Update: json.RawMessage(`{"configOptions":[{"id":"model","currentValue":"m-one"}]}`),
	}}
	got, ok := decodeEvent(ev).(sessionUpdateData)
	if !ok {
		t.Fatalf("decodeEvent returned %T, want sessionUpdateData", decodeEvent(ev))
	}
	if got.Kind != "config_option_update" {
		t.Fatalf("kind = %q", got.Kind)
	}
	var update sessionConfigUpdateData
	if err := json.Unmarshal(got.Update, &update); err != nil {
		t.Fatalf("unmarshal update: %v", err)
	}
	if len(update.ConfigOptions) != 1 || update.ConfigOptions[0].CurrentValue != "m-one" {
		t.Fatalf("unexpected config options %+v", update.ConfigOptions)
	}
}
