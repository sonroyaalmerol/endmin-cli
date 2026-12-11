package webui

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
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
	if items[0].Kind != kindAssistant {
		t.Fatalf("kind = %q, want assistant", items[0].Kind)
	}
	if status.RunID != "run-1" || status.Status != core.StatusRunning {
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
	if items[0].Kind != kindAssistant || items[0].Text != "before" {
		t.Fatalf("unexpected first item %+v", items[0])
	}
	if items[1].Kind != kindTool {
		t.Fatalf("unexpected second item %+v", items[1])
	}
	if items[2].Kind != kindAssistant || items[2].Text != "after" {
		t.Fatalf("unexpected third item %+v", items[2])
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
	if items[0].Kind != kindThought || items[1].Kind != kindAssistant {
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
	if status.ToolCalls != 1 {
		t.Fatalf("tool calls = %d, want 1", status.ToolCalls)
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
		return status.Pending == 1
	})
	items, _, _, _ := rec.snapshot(0)
	perm := items[0].Permission
	if perm == nil || perm.Resolved || len(perm.Options) != 1 || perm.Options[0].ID != "allow-once" {
		t.Fatalf("unexpected permission %+v", perm)
	}
	ch <- core.Event{Type: eventPermissionResolved, Data: agent.PermissionResolved{RequestID: "perm-1", OptionID: "allow-once", Kind: acp.PermissionAllowOnce}}
	eventually(t, func() bool {
		items, status, _, _ := rec.snapshot(0)
		return status.Pending == 0 && items[0].Permission.Resolved && items[0].Permission.OptionID == "allow-once"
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
	select {
	case <-wake:
	case <-time.After(2 * time.Second):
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
	if status.Status != core.StatusClosed {
		t.Fatalf("status = %q, want closed", status.Status)
	}
}

func TestRecordUserItem(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- textEvent(eventMessageChunk, "answer")
	eventually(t, func() bool {
		items, _, _, _ := rec.snapshot(0)
		return len(items) == 1 && items[0].Kind == kindAssistant
	})
	rec.addUser("do the thing", core.DeliverAsSteer)
	items, _, _, _ := rec.snapshot(0)
	if len(items) != 2 {
		t.Fatalf("items = %d, want 2", len(items))
	}
	user := items[1]
	if user.Kind != kindUser || user.Text != "do the thing" || user.Mode != core.DeliverAsSteer {
		t.Fatalf("unexpected user item %+v", user)
	}
}

func TestRecordEventsCapped(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	for i := 0; i < maxRecordEvents+2; i++ {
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
