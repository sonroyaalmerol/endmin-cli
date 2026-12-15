package webui

import (
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"reflect"
	"strings"
	"testing"
	"time"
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

func TestRecordKeepsTaskWorkflowType(t *testing.T) {
	ch := make(chan core.Event)
	rec := newRecord(ch, nil, "run-workflow", core.Task{Text: "task", WorkflowType: "coding"}, time.Now())
	if rec.task.WorkflowType != "coding" {
		t.Fatalf("record workflow type = %q, want coding", rec.task.WorkflowType)
	}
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

func TestRecordChunksSplitAfterTool(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- textEvent(eventMessageChunk, "before")
	ch <- core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Kind: acp.ToolKindRead, Title: "read"}}
	ch <- textEvent(eventMessageChunk, "after")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 3
	})
	items, _, _, _ := rec.snapshot(0)
	if items[0].Kind != string(kindAssistant) || items[0].Text != "before" {
		t.Fatalf("unexpected first item %+v", items[0])
	}
	if items[1].Kind != string(kindTool) {
		t.Fatalf("unexpected second item %+v", items[1])
	}
	if items[2].Kind != string(kindAssistant) || items[2].Text != "after" {
		t.Fatalf("unexpected third item %+v", items[2])
	}
}

func TestRecordThoughtStreamsThenYieldsToMessage(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- sessionTextEvent(eventThoughtChunk, "s1", "weigh ")
	ch <- sessionTextEvent(eventThoughtChunk, "s1", "options")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Text == "weigh options"
	})
	items, _, _, _ := rec.snapshot(0)
	if items[0].Kind != string(kindThought) {
		t.Fatalf("kind = %q, want thought", items[0].Kind)
	}
	if !items[0].Streaming {
		t.Fatal("a live thought item must stream")
	}
	if label := views.ThinkingLabel(items[0]); label != "Thinking…" {
		t.Fatalf("live label = %q", label)
	}
	_, _, _, beforeSeq := rec.snapshot(0)
	ch <- sessionTextEvent(eventMessageChunk, "s1", "final")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 2
	})
	items, _, _, _ = rec.snapshot(0)
	if items[0].Kind != string(kindThought) || items[0].Text != "weigh options" {
		t.Fatalf("thought item = %+v", items[0])
	}
	if items[0].Streaming {
		t.Fatal("the thought item kept streaming after the message started")
	}
	if label := views.ThinkingLabel(items[0]); label != "Thought for 1s" {
		t.Fatalf("collapsed label = %q", label)
	}
	if items[1].Kind != string(kindAssistant) || items[1].Text != "final" || !items[1].Streaming {
		t.Fatalf("message item = %+v", items[1])
	}
	if items[0].Index >= items[1].Index {
		t.Fatalf("thought index %d must precede the message index %d", items[0].Index, items[1].Index)
	}
	changed, _, _, _ := rec.snapshot(beforeSeq)
	if len(changed) != 2 {
		t.Fatalf("incremental snapshot = %+v, want the closed thought and the message", changed)
	}
	if changed[0].Kind != string(kindThought) || changed[0].Streaming {
		t.Fatalf("the finished thought was not re-emitted as collapsible: %+v", changed[0])
	}
	if changed[1].Kind != string(kindAssistant) || !changed[1].Streaming {
		t.Fatalf("incremental message = %+v", changed[1])
	}
}

func TestRecordThoughtChunkSeparateFromAssistant(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- textEvent(eventThoughtChunk, "hmm")
	ch <- textEvent(eventMessageChunk, "answer")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 2
	})
	items, _, _, _ := rec.snapshot(0)
	if items[0].Kind != string(kindThought) || items[1].Kind != string(kindAssistant) {
		t.Fatalf("unexpected kinds %q %q", items[0].Kind, items[1].Kind)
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

func TestRecordChannelCloseMarksEnded(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	close(ch)
	eventually(t, func() bool {
		_, _, ended, _ := rec.snapshot(0)
		return ended
	})
	_, status, _, _ := rec.snapshot(0)
	if status.Status.Status != core.StatusClosed {
		t.Fatalf("status = %q, want closed", status.Status.Status)
	}
}

func TestRecordUserItem(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- textEvent(eventMessageChunk, "answer")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Kind == string(kindAssistant)
	})
	ch <- core.Event{Type: eventUserMessage, Data: map[string]any{"text": "do the thing", "kind": core.DeliverAsSteer}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 2 && items[1].Kind == string(kindUser)
	})
	items, _, _, _ := rec.snapshot(0)
	if len(items) != 2 {
		t.Fatalf("items = %d, want 2", len(items))
	}
	user := items[1]
	if user.Kind != string(kindUser) || user.Text != "do the thing" || user.Mode != core.DeliverAsSteer {
		t.Fatalf("unexpected user item %+v", user)
	}
}

func TestRecordQueueAndUserMessage(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	queue := core.Queue{Steering: []string{"steer one"}, FollowUp: []string{"follow one"}}
	ch <- core.Event{Type: eventQueueUpdate, Data: queue}
	eventually(t, func() bool {
		_, status, _, _ := rec.snapshot(0)
		return len(status.Status.Queue.Steering) == 1 && len(status.Status.Queue.FollowUp) == 1
	})
	ch <- core.Event{Type: eventUserMessage, Data: map[string]any{"text": "steer one", "kind": "steer"}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Kind == string(kindUser)
	})
	items, _, _, _ := rec.snapshot(0)
	if items[0].Text != "steer one" || items[0].Mode != "steer" {
		t.Fatalf("unexpected user item %+v", items[0])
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

func TestAddRunNotice(t *testing.T) {
	rec := newRecord(nil, nil, "run-notice", core.Task{Text: "task"}, time.Now())
	rec.addRunNotice("error", "Abort failed", "cancel timed out")
	items, _, _, _ := rec.snapshot(0)
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	if items[0].Text != "Abort failed" || len(items[0].Lines) != 1 || items[0].Lines[0] != "cancel timed out" {
		t.Fatalf("notice = %+v", items[0])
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

func TestRecordSnapshotReemitsAssistantAfterToolCall(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- textEvent(eventMessageChunk, "partial answer")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Kind == string(kindAssistant) && items[0].Streaming
	})
	_, _, _, seq := rec.snapshot(0)
	ch <- core.Event{Type: eventToolCall, Data: acp.ToolCallUpdate{ToolCallID: "call-1", Kind: acp.ToolKindRead, Title: "read"}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(seq)
		for _, it := range items {
			if it.Kind == string(kindAssistant) {
				return !it.Streaming
			}
		}
		return false
	})
}

func TestRecordLastMessagePopulatedOnlyWhenEnded(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- textEvent(eventMessageChunk, "final answer")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Text == "final answer"
	})
	if _, status, _, _ := rec.snapshot(0); status.Status.LastMessage != "" {
		t.Fatalf("running LastMessage = %q, want empty", status.Status.LastMessage)
	}
	close(ch)
	eventually(t, func() bool {
		_, status, ended, _ := rec.snapshot(0)
		return ended && status.Status.LastMessage == "final answer"
	})
}

func TestRecordCompletionItemAndArtifact(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	path := "/tmp/agent/runs/run-abc/04_execute/execution.md"
	ch <- core.Event{Type: eventUINotify, Data: map[string]any{"level": "info", "message": "Workflow complete: " + path}}
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1
	})
	items, status, _, _ := rec.snapshot(0)
	item := items[0]
	if item.Kind != string(kindCompletion) || item.Text != "Workflow complete" || item.Meta != path {
		t.Fatalf("unexpected completion item %+v", item)
	}
	if len(status.Status.Artifacts) != 1 {
		t.Fatalf("artifacts = %+v", status.Status.Artifacts)
	}
	want := "/workflow/file?path=runs%2Frun-abc%2F04_execute%2Fexecution.md"
	if status.Status.Artifacts[0].Href != want {
		t.Fatalf("artifact href = %q, want %q", status.Status.Artifacts[0].Href, want)
	}
	if status.Status.Artifacts[0].Label != "execution.md" {
		t.Fatalf("artifact label = %q", status.Status.Artifacts[0].Label)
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

func TestRecordSnapshotCarriesOneChrome(t *testing.T) {
	rec, ch := startRecord(t, "run-snapshot")
	defer close(ch)
	ch <- textEvent(eventMessageChunk, "hello")
	eventually(t, func() bool {
		_, _, _, seq := rec.snapshot(0)
		return seq > 0
	})
	_, chrome, ended, seq := rec.snapshot(0)
	rec.mu.Lock()
	want := rec.statusLocked()
	seqNow := rec.seq
	task := rec.task.Text
	rec.mu.Unlock()
	if seqNow != seq {
		t.Fatalf("snapshot seq = %d, record seq = %d", seq, seqNow)
	}
	if ended {
		t.Fatal("snapshot reports an ended record")
	}
	if !reflect.DeepEqual(chrome.Status, want) {
		t.Fatalf("chrome status = %+v, statusLocked = %+v", chrome.Status, want)
	}
	if chrome.RunID != "run-snapshot" || chrome.Task != task {
		t.Fatalf("chrome identity = %q/%q", chrome.RunID, chrome.Task)
	}
}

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
