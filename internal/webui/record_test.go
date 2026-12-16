package webui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition not satisfied before timeout")
}

func startRecord(t *testing.T, id string) (*record, chan core.Event) {
	t.Helper()
	ch := make(chan core.Event, 64)
	rec := newRecord(ch, nil, id, core.Task{Text: "task"}, time.Now())
	go rec.consume()
	return rec, ch
}

func textEvent(eventType, text string) core.Event {
	return core.Event{Type: eventType, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: text}}}
}

func TestRecordCoalescesChunks(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- textEvent(eventMessageChunk, "Hel")
	ch <- textEvent(eventMessageChunk, "lo")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Text == "Hello"
	})
	items, status, _, seq := rec.snapshot(0)
	if items[0].Kind != string(kindAssistant) {
		t.Fatalf("kind = %q, want assistant", items[0].Kind)
	}
	if status.Status.RunID != "run-1" || status.Status.Status != core.StatusRunning {
		t.Fatalf("unexpected status %+v", status)
	}
	if seq == 0 {
		t.Fatal("sequence not advanced")
	}
}

func TestRecordToolUpdateMergesByID(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Kind: acp.ToolKindEdit, Title: "edit", Status: acp.ToolStatusInProgress}}
	old := "one\n"
	ch <- core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{
		ToolCallID: "call-1",
		Status:     acp.ToolStatusCompleted,
		Content:    []acp.ToolCallContent{{Type: "diff", Path: "a.go", OldText: &old, NewText: "two\n"}},
		Locations:  []acp.ToolCallLocation{{Path: "a.go"}},
	}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Tool != nil && items[0].Tool.Status == acp.ToolStatusCompleted
	})
	items, status, _, _ := rec.snapshot(0)
	tool := items[0].Tool
	if tool.Title != "edit" || tool.Kind != acp.ToolKindEdit {
		t.Fatalf("unexpected tool %+v", tool)
	}
	if len(tool.Diffs) != 1 || tool.Diffs[0].Path != "a.go" || len(tool.Diffs[0].Lines) == 0 {
		t.Fatalf("unexpected diffs %+v", tool.Diffs)
	}
	if len(tool.Locations) != 1 || tool.Locations[0] != "a.go" {
		t.Fatalf("unexpected locations %+v", tool.Locations)
	}
	if status.Status.ToolCalls != 1 {
		t.Fatalf("tool calls = %d, want 1", status.Status.ToolCalls)
	}
}

func TestRecordPermissionLifecycle(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventPermissionRequest, Data: agent.PermissionPrompt{
		RequestID: "perm-1",
		ToolCall:  acp.ToolCallUpdate{ToolCallID: "call-1", Kind: acp.ToolKindExecute, Title: "run tests"},
		Options:   []acp.PermissionOption{{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce}},
	}}
	eventually(t, func() bool {
		_, status, _, _ := rec.snapshot(0)
		return status.Status.Pending == 1
	})
	items, _, _, _ := rec.snapshot(0)
	perm := items[0].Permission
	if perm == nil || perm.Resolved || len(perm.Options) != 1 || perm.Options[0].ID != "allow-once" {
		t.Fatalf("unexpected permission %+v", perm)
	}
	ch <- core.Event{Type: eventPermissionResolved, Data: agent.PermissionResolved{RequestID: "perm-1", OptionID: "allow-once", Kind: acp.PermissionAllowOnce}}
	eventually(t, func() bool {
		items, status, _, _ := rec.snapshot(0)
		return status.Status.Pending == 0 && items[0].Permission.Resolved && items[0].Permission.OptionID == "allow-once"
	})
}

func TestRecordWaiterSignalled(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	wake, cancel := rec.wait()
	defer cancel()
	for {
		select {
		case <-wake:
			continue
		default:
		}
		break
	}
	ch <- textEvent(eventMessageChunk, "hello")
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-wake:
	case <-timer.C:
		t.Fatal("waiter not signalled")
	}
}

func TestRecordEventsCapped(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	for range maxRecordEvents + 2 {
		ch <- core.Event{Type: eventModeUpdate}
	}
	eventually(t, func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return len(rec.events) == maxRecordEvents && rec.truncated == 2
	})
}

func TestRecordCheckLifecycle(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventCheckStarted, Data: checkStartedData{Stage: "execute", Scope: "all", Checks: []string{"go test"}}}
	ch <- core.Event{Type: eventCheckFinished, Data: checkFinishedData{ID: "ev-1", Passed: 14, Failed: 0}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Check != nil && items[0].Check.Finished
	})
	items, _, _, _ := rec.snapshot(0)
	if items[0].Check.Passed != 14 || items[0].Meta != "ev-1" {
		t.Fatalf("unexpected check %+v meta %q", items[0].Check, items[0].Meta)
	}
}

func TestRecordResolveUI(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventUIRequest, Data: map[string]any{"requestId": "req/one", "kind": "editor", "title": "Edit", "content": "draft"}}
	eventually(t, func() bool {
		_, status, _, _ := rec.snapshot(0)
		return status.Status.Pending == 1
	})
	view, ok := rec.resolveUI("req/one", "answer", true)
	if !ok {
		t.Fatal("request not resolved")
	}
	if view.UI == nil || !view.UI.Resolved || view.UI.Value != "answer" || view.UI.Cancelled {
		t.Fatalf("unexpected request %+v", view.UI)
	}
	_, status, _, _ := rec.snapshot(0)
	if status.Status.Pending != 0 {
		t.Fatalf("pending = %d, want 0", status.Status.Pending)
	}
	if !strings.HasPrefix(view.ID, "ui-req_one-") || strings.ContainsAny(view.ID, "/.") {
		t.Fatalf("dom id = %q", view.ID)
	}
}

func TestRecordFinishExpiresPending(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventPermissionRequest, Data: agent.PermissionPrompt{RequestID: "perm-1", Options: []acp.PermissionOption{{OptionID: "allow-once", Name: "Allow", Kind: acp.PermissionAllowOnce}}}}
	ch <- core.Event{Type: eventUIRequest, Data: map[string]any{"requestId": "ui-1", "kind": "select", "title": "Pick", "options": []string{"a", "b"}}}
	eventually(t, func() bool {
		_, status, _, _ := rec.snapshot(0)
		return status.Status.Pending == 2
	})
	close(ch)
	eventually(t, func() bool {
		_, _, ended, _ := rec.snapshot(0)
		return ended
	})
	items, status, _, _ := rec.snapshot(0)
	if status.Status.Pending != 0 {
		t.Fatalf("pending = %d, want 0", status.Status.Pending)
	}
	for _, item := range items {
		switch item.Kind {
		case "permission":
			if !item.Permission.Resolved || !item.Permission.Expired || !item.Permission.Cancelled {
				t.Fatalf("unexpected permission %+v", item.Permission)
			}
		case "uirequest":
			if !item.UI.Resolved || !item.UI.Expired || !item.UI.Cancelled {
				t.Fatalf("unexpected ui request %+v", item.UI)
			}
		}
	}
}

func TestSafeID(t *testing.T) {
	cases := map[string]string{
		"call-1":       "call-1",
		"":             "x",
		"already_safe": "already_safe",
	}
	for input, want := range cases {
		if got := safeID(input); got != want {
			t.Fatalf("safeID(%q) = %q, want %q", input, got, want)
		}
	}
	for input, prefix := range map[string]string{"req/one": "req_one-", "abc.def": "abc_def-"} {
		got := safeID(input)
		if !strings.HasPrefix(got, prefix) || strings.ContainsAny(got, "/.") {
			t.Fatalf("safeID(%q) = %q", input, got)
		}
	}
}

func TestRecordPanesStampSharedAcrossConsumers(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Kind: acp.ToolKindEdit, Title: "edit", Status: acp.ToolStatusInProgress}}
	eventually(t, func() bool {
		panes, stamp := rec.panes()
		return stamp != 0 && len(panes.Files) == 0
	})
	firstPanes, firstStamp := rec.panes()
	secondPanes, secondStamp := rec.panes()
	if firstStamp == 0 || firstStamp != secondStamp {
		t.Fatalf("stamps = %d, %d, want equal and non-zero", firstStamp, secondStamp)
	}
	if len(firstPanes.Files) != 0 || len(secondPanes.Files) != 0 {
		t.Fatalf("panes files = %d, %d, want 0", len(firstPanes.Files), len(secondPanes.Files))
	}

	old := "one\n"
	ch <- core.Event{Type: eventToolCallUpdate, Data: acp.ToolCallUpdate{
		ToolCallID: "call-1",
		Status:     acp.ToolStatusCompleted,
		Content:    []acp.ToolCallContent{{Type: "diff", Path: "a.go", OldText: &old, NewText: "two\n"}},
	}}
	eventually(t, func() bool {
		_, stamp := rec.panes()
		return stamp > secondStamp
	})
	thirdPanes, thirdStamp := rec.panes()
	fourthPanes, fourthStamp := rec.panes()
	if thirdStamp == secondStamp {
		t.Fatal("completed tool did not advance the stamp")
	}
	if thirdStamp != fourthStamp {
		t.Fatalf("stamps = %d, %d, want equal", thirdStamp, fourthStamp)
	}
	if len(thirdPanes.Files) != 1 || len(fourthPanes.Files) != 1 {
		t.Fatalf("panes files = %d, %d, want 1", len(thirdPanes.Files), len(fourthPanes.Files))
	}
}

func TestRecordSessionEvents(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventSessionStart, Data: map[string]any{"stage": 0, "name": "research", "live": true}}
	ch <- core.Event{Type: eventSessionUpdate, Data: agent.SessionUpdateData{
		Kind:   "config_option_update",
		Update: json.RawMessage(`{"configOptions":[{"id":"model","currentValue":"m-two"},{"id":"thought_level","currentValue":"high"}]}`),
	}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 2
	})
	items, status, _, _ := rec.snapshot(0)
	if items[0].Text != "Session started · research (live)" {
		t.Fatalf("session start notice = %q", items[0].Text)
	}
	if items[0].Level != "session" {
		t.Fatalf("session start level = %q", items[0].Level)
	}
	if items[1].Text != "Session config" || len(items[1].Lines) != 1 || !strings.Contains(items[1].Lines[0], "model = m-two") {
		t.Fatalf("unexpected session config notice %+v", items[1])
	}
	if status.Status.Model != "m-two" || status.Status.Effort != "high" {
		t.Fatalf("status model/effort = %q/%q", status.Status.Model, status.Status.Effort)
	}
	ch <- core.Event{Type: eventSessionUpdate, Data: agent.SessionUpdateData{
		Kind:   "config_option_update",
		Update: json.RawMessage(`{"configOptions":[{"id":"model","currentValue":"m-two"},{"id":"thought_level","currentValue":"high"}]}`),
	}}
	ch <- core.Event{Type: eventSessionUpdate, Data: agent.SessionUpdateData{
		Kind:   "available_commands_update",
		Update: json.RawMessage(`{"availableCommands":[{"name":"compact"},{"name":"review"}]}`),
	}}
	eventually(t, func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return len(rec.events) == 4
	})
	items, status, _, _ = rec.snapshot(0)
	if len(items) != 2 {
		t.Fatalf("repeated config and command updates rendered %d items, want 2", len(items))
	}
	if status.Status.Model != "m-two" || status.Status.Effort != "high" {
		t.Fatalf("status model/effort after repeats = %q/%q", status.Status.Model, status.Status.Effort)
	}
	ch <- core.Event{Type: eventSessionUpdate, Data: agent.SessionUpdateData{
		Kind:   "config_option_update",
		Update: json.RawMessage(`{"configOptions":[{"id":"model","currentValue":"m-three"},{"id":"thought_level","currentValue":"high"}]}`),
	}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 3
	})
	items, status, _, _ = rec.snapshot(0)
	if items[2].Text != "Session config" || len(items[2].Lines) != 1 {
		t.Fatalf("unexpected session config notice %+v", items[2])
	}
	if items[2].Lines[0] != "model = m-three" {
		t.Fatalf("session config lines = %q, want only the changed option", items[2].Lines[0])
	}
	if status.Status.Model != "m-three" || status.Status.Effort != "high" {
		t.Fatalf("status model/effort after change = %q/%q", status.Status.Model, status.Status.Effort)
	}
}

func TestRecordSessionUpdateUnknownKindSkipped(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventSessionUpdate, Data: agent.SessionUpdateData{Kind: "tool_call", Update: json.RawMessage(`{"toolCallId":"call-1"}`)}}
	eventually(t, func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return len(rec.events) == 1
	})
	items, _, _, _ := rec.snapshot(0)
	if len(items) != 0 {
		t.Fatalf("unknown session update rendered %d items", len(items))
	}
}

func TestFinishIgnoresEntriesWithoutDetail(t *testing.T) {
	rec := newRecord(nil, nil, "run-finish", core.Task{Text: "task"}, time.Now())
	rec.permissions["perm"] = &item{ID: "perm"}
	rec.uiRequests["ui"] = &item{ID: "ui"}
	rec.finish()
	if !rec.isEnded() {
		t.Fatal("record did not end")
	}
	if len(rec.permissions) != 0 || len(rec.uiRequests) != 0 {
		t.Fatal("finish kept the resolved entry maps")
	}
}

func TestRecordToolInputIsPrettyPrinted(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{
		ToolCallID: "call-1",
		Kind:       acp.ToolKindEdit,
		RawInput:   json.RawMessage(`{"path":"a.go","content":"package a"}`),
	}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Tool != nil && items[0].Tool.Input != ""
	})
	items, _, _, _ := rec.snapshot(0)
	input := items[0].Tool.Input
	if !strings.Contains(input, "\n  \"path\": \"a.go\"") {
		t.Fatalf("input not indented: %q", input)
	}
	if strings.Contains(input, "\u0000") {
		t.Fatal("input contains a null byte")
	}
}

func TestRecordToolInputTruncated(t *testing.T) {
	long := strings.Repeat("x", maxToolInput+32)
	raw, err := json.Marshal(map[string]string{"content": long})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: "call-1", RawInput: raw}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Tool != nil && items[0].Tool.Input != ""
	})
	items, _, _, _ := rec.snapshot(0)
	input := items[0].Tool.Input
	if !strings.HasSuffix(input, "… (truncated)") {
		t.Fatalf("input not marked truncated: %q", input[len(input)-32:])
	}
	if len(input) > maxToolInput+len("\n… (truncated)") {
		t.Fatalf("input length = %d", len(input))
	}
}

func sessionTextEvent(eventType, session, text string) core.Event {
	return core.Event{Type: eventType, SessionID: session, Data: agent.TextChunk{Content: acp.ContentBlock{Type: "text", Text: text}}}
}

func TestRecordChunksSplitBySession(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- sessionTextEvent(eventThoughtChunk, "session-one", "first")
	ch <- sessionTextEvent(eventThoughtChunk, "session-two", "second")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 2
	})
	items, _, _, _ := rec.snapshot(0)
	if items[0].Kind != string(kindThought) || items[0].Session != "session-one" || items[0].Text != "first" {
		t.Fatalf("unexpected first item %+v", items[0])
	}
	if items[1].Kind != string(kindThought) || items[1].Session != "session-two" || items[1].Text != "second" {
		t.Fatalf("unexpected second item %+v", items[1])
	}
}

func TestRecordActivityTracksStreamingKind(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- sessionTextEvent(eventThoughtChunk, "s1", "thinking")
	eventually(t, func() bool {
		_, status, _, _ := rec.snapshot(0)
		return status.Status.Activity == "Thinking…"
	})
	_, status, _, _ := rec.snapshot(0)
	if status.Status.ActivityKind != "thinking" {
		t.Fatalf("activity kind = %q, want thinking", status.Status.ActivityKind)
	}
	ch <- sessionTextEvent(eventMessageChunk, "s1", "answer")
	eventually(t, func() bool {
		_, status, _, _ := rec.snapshot(0)
		return status.Status.Activity == "Responding…"
	})
	close(ch)
	eventually(t, func() bool {
		_, _, ended, _ := rec.snapshot(0)
		return ended
	})
	_, status, _, _ = rec.snapshot(0)
	if status.Status.ActivityKind != "completed" || !strings.HasPrefix(status.Status.Activity, "Completed in ") {
		t.Fatalf("ended activity = %q (%q)", status.Status.Activity, status.Status.ActivityKind)
	}
}

func TestRecordStreamingClearsWhenChunksResetAndFinish(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- sessionTextEvent(eventThoughtChunk, "s1", "thinking")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Streaming
	})
	ch <- core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Kind: acp.ToolKindRead, Title: "read"}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 2 && !items[0].Streaming
	})
	ch <- sessionTextEvent(eventThoughtChunk, "s1", "more")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 3 && items[2].Streaming
	})
	close(ch)
	eventually(t, func() bool {
		_, _, ended, _ := rec.snapshot(0)
		return ended
	})
	items, _, _, _ := rec.snapshot(0)
	if items[2].Streaming {
		t.Fatal("finished record kept a streaming item")
	}
}

func TestRecordPlanEntriesStructured(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventPlan, Data: planData{Entries: []planEntryData{
		{Content: "Reproduce", Status: "completed", Priority: "high"},
		{Content: "Fix", Status: "in_progress", Priority: "high"},
		{Content: "Verify", Status: "pending"},
	}}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1
	})
	items, _, _, _ := rec.snapshot(0)
	if len(items[0].Plan) != 3 || items[0].Plan[1].Content != "Fix" || items[0].Plan[1].Priority != "high" {
		t.Fatalf("plan entries = %+v", items[0].Plan)
	}
	if len(items[0].Lines) != 3 || items[0].Lines[0] != "[completed] Reproduce (high)" {
		t.Fatalf("plan lines = %+v", items[0].Lines)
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

func TestTheSessionStatusIsTheUsageThePageShows(t *testing.T) {
	ev := core.Event{Type: eventSessionStatus, Data: core.Activity{Busy: true, Usage: core.Usage{Context: 100, Window: 1000, Input: 7, Output: 5}}}
	got, ok := decodeEvent(ev).(core.Activity)
	if !ok || got.Usage.Context != 100 || got.Usage.Window != 1000 || got.Usage.Input != 7 || got.Usage.Output != 5 {
		t.Fatalf("decodeEvent = %#v", decodeEvent(ev))
	}
	r := newRecord(nil, nil, "run-status", core.Task{Text: "task"}, time.Now())
	r.apply(ev)
	r.apply(ev)
	if r.usage != (usageTotals{Used: 100, Size: 1000, Prompt: 7, Completion: 5}) {
		t.Fatalf("two status events gave %+v; the page shows the host's numbers, it adds nothing up", r.usage)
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

func TestASecretAnswerIsNotKeptOnThePage(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventUIRequest, Data: map[string]any{"requestId": "s1", "kind": "secret", "title": "Secret db"}}
	eventually(t, func() bool {
		_, status, _, _ := rec.snapshot(0)
		return status.Status.Pending == 1
	})
	items, _, _, _ := rec.snapshot(0)
	var page strings.Builder
	if err := views.UIRequestCardView(items[0], "run-1", true).Render(t.Context(), &page); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `type="password"`) || strings.Contains(page.String(), "<textarea") {
		t.Fatalf("the secret is typed in the open: %s", page.String())
	}
	view, ok := rec.resolveUI("s1", "hunter2-xyz", true)
	if !ok || view.UI.Value != "" {
		t.Fatalf("resolved card = %+v, want no value", view.UI)
	}
}
