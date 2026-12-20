package core

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

func toolEvent(id, name, status, input, text string) agent.Event {
	call := acp.ToolCallUpdate{ToolCallID: id, Name: name, Status: status, RawInput: json.RawMessage(input)}
	if text != "" {
		block := acp.TextBlock(text)
		call.Content = []acp.ToolCallContent{{Type: "content", Content: &block}}
	}
	return agent.Event{Type: agent.EventToolCallUpdate, Data: call}
}

func pendingText(job string) string {
	return fmt.Sprintf(toolbridge.JobPendingFmt, "implement_worker", job, defaultCallBudget, 1, 8, WaitToolName, job, toolbridge.JobBlocksAll)
}

func TestWaitingForAWorkerIsPartOfTheCallThatStartedIt(t *testing.T) {
	var table toolbridge.JobTable
	for _, id := range []string{"job-a", "job-b"} {
		table.Add(toolbridge.NewJob(id, "", nil))
	}
	f := toolbridge.NewWaitFold(table.WasIssued, isWait)
	for n, step := range []struct {
		event  agent.Event
		id     string // of the call shown; empty for nothing shown
		status string
		text   string
	}{
		{toolEvent("a", "implement_worker", acp.ToolStatusInProgress, `{}`, ""), "a", acp.ToolStatusInProgress, ""},
		{toolEvent("b", "discover_worker", acp.ToolStatusInProgress, `{}`, ""), "b", acp.ToolStatusInProgress, ""},
		{toolEvent("a", "", acp.ToolStatusCompleted, ``, pendingText("job-a")), "a", acp.ToolStatusInProgress, ""},
		{toolEvent("b", "", acp.ToolStatusCompleted, ``, pendingText("job-b")), "b", acp.ToolStatusInProgress, ""},
		// Which job it waits for comes with a later update.
		{toolEvent("w1", WaitToolName, acp.ToolStatusPending, ``, ""), "", "", ""},
		{toolEvent("w1", "", acp.ToolStatusInProgress, `{"arguments":{"job":"job-a"}}`, "editing main.go"), "a", acp.ToolStatusInProgress, "editing main.go"},
		{toolEvent("w1", "", acp.ToolStatusCompleted, ``, pendingText("job-a")), "a", acp.ToolStatusInProgress, ""},
		{toolEvent("w2", WaitToolName, acp.ToolStatusInProgress, `{"job":"job-b"}`, ""), "b", acp.ToolStatusInProgress, ""},
		{toolEvent("w2", "", acp.ToolStatusFailed, ``, "found nothing"), "b", acp.ToolStatusFailed, "found nothing"},
		{toolEvent("w3", WaitToolName, acp.ToolStatusInProgress, `{"job":"job-a"}`, ""), "a", acp.ToolStatusInProgress, ""},
		{toolEvent("w3", "", acp.ToolStatusCompleted, ``, "implemented"), "a", acp.ToolStatusCompleted, "implemented"},
		// Output that only quotes such a notice is left alone.
		{toolEvent("c", "bash", acp.ToolStatusCompleted, `{}`, pendingText("made-up")), "c", acp.ToolStatusCompleted, pendingText("made-up")},
	} {
		got, shown := f.Fold(step.event)
		if !shown || step.id == "" {
			if shown != (step.id != "") {
				t.Fatalf("step %d: shown = %v", n, shown)
			}
			continue
		}
		call := got.Data.(acp.ToolCallUpdate)
		text := ""
		if len(call.Content) > 0 {
			text = call.Content[0].Content.Text
		}
		if call.ToolCallID != step.id || call.Status != step.status || text != step.text {
			t.Fatalf("step %d: %s is %s with %q, want %+v", n, call.ToolCallID, call.Status, text, step)
		}
	}
	if _, shown := f.Fold(toolEvent("late", WaitToolName, acp.ToolStatusInProgress, `{"job":"job-a"}`, "")); shown {
		t.Fatal("a late wait reopened a finished job")
	}
}
