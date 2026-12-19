package app

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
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

func TestDecodeTypedPayloadsMatchJSON(t *testing.T) {
	line := 7
	oldText := "old"
	events := []struct {
		name string
		ev   core.Event
	}{
		{"message chunk", core.Event{Type: eventMessageChunk, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: "hello"}}}},
		{"thought chunk", core.Event{Type: eventThoughtChunk, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: "thinking"}}}},
		{"turn start", core.Event{Type: eventTurnStart, Data: agent.TurnStart{Cwd: "/work", Mode: "code", Model: "claude"}}},
		{"turn end", core.Event{Type: eventTurnEnd, Data: agent.TurnEnd{StopReason: acp.StopEndTurn, ErrorMessage: "failed"}}},
		{"mode update", core.Event{Type: eventModeUpdate, Data: agent.ModeUpdate{ModeID: "code"}}},
		{"agent error", core.Event{Type: eventError, Data: agent.ErrorData{Message: "boom"}}},
		{"core error", core.Event{Type: eventError, Data: core.ErrorData{Message: "boom"}}},
		{"session update", core.Event{Type: eventSessionUpdate, Data: agent.SessionUpdateData{Kind: "tool_call_update", Update: json.RawMessage(`{"toolCallId":"call-1"}`)}}},
		{"session update empty", core.Event{Type: eventSessionUpdate, Data: agent.SessionUpdateData{Kind: "tool_call_update"}}},
		{"permission request", core.Event{Type: eventPermissionRequest, Data: agent.PermissionPrompt{
			RequestID: "perm-1",
			SessionID: "sess-1",
			ToolCall:  acp.ToolCallUpdate{ToolCallID: "call-1", Title: "Run tests", Kind: acp.ToolKindExecute},
			Options: []acp.PermissionOption{
				{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
				{OptionID: "reject-once", Name: "Reject", Kind: acp.PermissionRejectOnce},
			},
		}}},
		{"permission request empty options", core.Event{Type: eventPermissionRequest, Data: agent.PermissionPrompt{
			RequestID: "perm-1",
			SessionID: "sess-1",
			Options:   []acp.PermissionOption{},
		}}},
		{"permission resolved", core.Event{Type: eventPermissionResolved, Data: agent.PermissionResolved{
			RequestID: "perm-1",
			SessionID: "sess-1",
			OptionID:  "allow-once",
			Kind:      acp.PermissionAllowOnce,
			Cancelled: false,
		}}},
		{"tool call", core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{
			ToolCallID: "call-1",
			Title:      "edit file",
			Name:       "edit_file",
			Kind:       acp.ToolKindEdit,
			Status:     acp.ToolStatusInProgress,
			Content: []acp.ToolCallContent{{
				Type:    "diff",
				Content: &acp.ContentBlock{Type: "text", Text: "package main"},
				Path:    "main.go",
				OldText: &oldText,
				NewText: "package main\n",
			}},
			Locations: []acp.ToolCallLocation{{Path: "main.go", Line: &line}},
			RawInput:  json.RawMessage(`{"path":"main.go"}`),
		}}},
		{"tool call update", core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{
			ToolCallID: "call-1",
			Status:     acp.ToolStatusCompleted,
			RawOutput:  json.RawMessage(`"ok"`),
		}}},
		{"tool call empty slices", core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{
			ToolCallID: "call-1",
			Content:    []acp.ToolCallContent{},
			Locations:  []acp.ToolCallLocation{},
		}}},
		{"plan", core.Event{Type: eventPlan, Data: acp.Plan{Entries: []acp.PlanEntry{
			{Content: "edit", Priority: "high", Status: "pending"},
		}}}},
		{"plan nil entries", core.Event{Type: eventPlan, Data: acp.Plan{}}},
		{"account update", core.Event{Type: eventAccountUpdate, Data: core.AccountUpdate{Provider: "openai", Account: "work", From: "personal", Reason: "switch"}}},
		{"user message", core.Event{Type: eventUserMessage, Data: core.UserMessageData{Text: "fix it", Kind: "prompt"}}},
		{"workflow update", core.Event{Type: eventWorkflowUpdate, Data: core.WorkflowInfo{Name: "coding", Title: "Coding"}}},
		{"agent fallback", core.Event{Type: eventAgentFallback, Data: core.AgentFallback{Agent: "agy", LogFile: "/tmp/agy.log", Reason: "missing"}}},
		{"agent unverified", core.Event{Type: eventAgentUnverified, Data: core.AgentFallback{Agent: "agy", LogFile: "/tmp/agy.log", Reason: "missing"}}},
		{"policy violation", core.Event{Type: eventPolicyViolation, Data: core.PolicyViolation{
			ToolCall: acp.ToolCallUpdate{ToolCallID: "call-1", Title: "rm -rf", Content: []acp.ToolCallContent{{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "denied"}}}},
			Reason:   "blocked",
		}}},
		{"tool images", core.Event{Type: eventToolImages, Data: core.ToolImagesData{
			Tool:   "screenshot",
			Images: []core.ImageData{{MediaType: "image/png", Data: "aGVsbG8="}},
		}}},
		{"user images", core.Event{Type: eventUserImages, Data: core.UserImagesData{
			Images: []core.ImageData{{MediaType: "image/png", Data: "aGVsbG8="}},
		}}},
		{"check started", core.Event{Type: eventCheckStarted, Data: coding.CheckStartedData{
			Run:    "run-1",
			Stage:  "execute",
			Checks: []string{"go test ./..."},
			Scope:  "all",
		}}},
		{"check finished", core.Event{Type: eventCheckFinished, Data: coding.CheckFinishedData{
			ID:      "run-1",
			Passed:  3,
			Failed:  1,
			New:     1,
			Unknown: 1,
			Fixed:   1,
			Flaky:   1,
		}}},
		{"verdict", core.Event{Type: eventVerdict, Data: coding.VerdictData{Stage: "execute", Verdict: "accept", Reason: "done"}}},
		{"output rejected", core.Event{Type: eventOutputRejected, Data: coding.OutputRejectedData{Stage: "execute", Violations: []string{"missing test"}}}},
		{"output accepted", core.Event{Type: eventOutputAccepted, Data: coding.OutputAcceptedData{Stage: "execute", Path: "out.md", Outcome: "accept", Markdown: "# Summary"}}},
		{"evidence report", core.Event{Type: eventEvidenceReport, Data: coding.EvidenceReportData{Stage: "execute", Unverified: []string{"lint"}, Reasons: []string{"skipped"}}}},
		{"evidence report empty slices", core.Event{Type: eventEvidenceReport, Data: coding.EvidenceReportData{Stage: "execute", Unverified: []string{}, Reasons: []string{}}}},
		{"transition", core.Event{Type: eventTransition, Data: coding.TransitionData{Active: true, Label: "design"}}},
	}
	for _, tc := range events {
		t.Run(tc.name, func(t *testing.T) {
			typed := decode(tc.ev)
			if _, ok := typed.(rawEventData); ok {
				t.Fatalf("typed decode returned rawEventData: %#v", typed)
			}
			raw, err := json.Marshal(tc.ev.Data)
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			var fields map[string]any
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatalf("unmarshal payload into map: %v", err)
			}
			mapped := decode(core.Event{Type: tc.ev.Type, Data: fields})
			if !reflect.DeepEqual(typed, mapped) {
				t.Fatalf("typed decode = %#v, want JSON decode %#v", typed, mapped)
			}
		})
		t.Run(tc.name+" with another event type", func(t *testing.T) {
			mismatched := decode(core.Event{Type: "other_event", Data: tc.ev.Data})
			if _, ok := mismatched.(rawEventData); !ok {
				t.Fatalf("decode with another event type = %T, want rawEventData", mismatched)
			}
		})
	}
}

var decodedEventSink any

func BenchmarkDecodeEvents(b *testing.B) {
	line := 42
	events := []core.Event{
		{Type: eventMessageChunk, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: "hello world"}}},
		{Type: eventThoughtChunk, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: "thinking"}}},
		{Type: eventTurnStart, Data: agent.TurnStart{Cwd: "/work", Mode: "code", Model: "claude"}},
		{Type: eventTurnEnd, Data: agent.TurnEnd{StopReason: acp.StopEndTurn}},
		{Type: eventUserMessage, Data: core.UserMessageData{Text: "fix it", Kind: "prompt"}},
		{Type: eventToolCall, Data: acp.ToolCallUpdate{
			ToolCallID: "call-1",
			Title:      "read_file",
			Kind:       acp.ToolKindRead,
			Status:     acp.ToolStatusInProgress,
			Content:    []acp.ToolCallContent{{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "package main"}}},
			Locations:  []acp.ToolCallLocation{{Path: "main.go", Line: &line}},
			RawInput:   json.RawMessage(`{"path":"main.go"}`),
		}},
		{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{
			ToolCallID: "call-1",
			Status:     acp.ToolStatusCompleted,
			Content:    []acp.ToolCallContent{{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "ok"}}},
			RawOutput:  json.RawMessage(`"ok"`),
		}},
		{Type: eventPlan, Data: acp.Plan{Entries: []acp.PlanEntry{{Content: "edit", Priority: "high", Status: "pending"}}}},
		{Type: eventPermissionRequest, Data: agent.PermissionPrompt{
			RequestID: "perm-1",
			SessionID: "sess-1",
			ToolCall:  acp.ToolCallUpdate{ToolCallID: "call-1", Title: "run tests", Kind: acp.ToolKindExecute},
			Options:   []acp.PermissionOption{{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce}},
		}},
		{Type: eventPermissionResolved, Data: agent.PermissionResolved{RequestID: "perm-1", SessionID: "sess-1", OptionID: "allow-once", Kind: acp.PermissionAllowOnce}},
		{Type: eventError, Data: core.ErrorData{Message: "boom"}},
		{Type: eventAccountUpdate, Data: core.AccountUpdate{Provider: "openai", Account: "work", From: "personal"}},
		{Type: eventPolicyViolation, Data: core.PolicyViolation{ToolCall: acp.ToolCallUpdate{ToolCallID: "call-1", Title: "rm -rf"}, Reason: "denied"}},
		{Type: eventAgentFallback, Data: core.AgentFallback{Agent: "agy", LogFile: "/tmp/agy.log", Reason: "missing"}},
		{Type: eventWorkflowUpdate, Data: core.WorkflowInfo{Name: "coding", Title: "Coding"}},
		{Type: eventSessionUpdate, Data: agent.SessionUpdateData{Kind: "tool_call_update", Update: json.RawMessage(`{"toolCallId":"call-1","status":"completed"}`)}},
		{Type: eventCheckStarted, Data: coding.CheckStartedData{Run: "run-1", Stage: "execute", Checks: []string{"go test ./..."}, Scope: "all"}},
		{Type: eventCheckFinished, Data: coding.CheckFinishedData{ID: "run-1", Passed: 1}},
		{Type: eventVerdict, Data: coding.VerdictData{Stage: "execute", Verdict: "accept", Reason: "done"}},
		{Type: eventOutputAccepted, Data: coding.OutputAcceptedData{Stage: "execute", Path: "out.md", Outcome: "accept", Markdown: "# Summary"}},
		{Type: eventOutputRejected, Data: coding.OutputRejectedData{Stage: "execute", Violations: []string{"missing test"}}},
		{Type: eventEvidenceReport, Data: coding.EvidenceReportData{Stage: "execute", Unverified: []string{"lint"}, Reasons: []string{"skipped"}}},
		{Type: eventTransition, Data: coding.TransitionData{Active: true, Label: "design"}},
		{Type: eventModeUpdate, Data: agent.ModeUpdate{ModeID: "code"}},
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, ev := range events {
			decodedEventSink = decode(ev)
		}
	}
}
