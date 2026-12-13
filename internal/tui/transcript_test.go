package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
)

func stripped(s string) string {
	return ansi.Strip(s)
}

func messageChunk(text string) core.Event {
	return core.Event{Type: eventMessageChunk, Data: agent.TextChunk{Content: acp.TextBlock(text)}}
}

func thoughtChunk(text string) core.Event {
	return core.Event{Type: eventThoughtChunk, Data: agent.TextChunk{Content: acp.TextBlock(text)}}
}

func toolEvent(call acp.ToolCallUpdate) core.Event {
	return core.Event{Type: eventToolCall, Data: call}
}

func toolUpdate(call acp.ToolCallUpdate) core.Event {
	return core.Event{Type: eventToolCallUpdate, Data: call}
}

func newTestTranscript() *transcript {
	tr := newTranscript(newStyles())
	tr.setSize(80)
	return tr
}

func TestTranscriptAccumulatesChunks(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("Hel"))
	tr.apply(messageChunk("lo"))
	got := stripped(tr.render())
	if !strings.Contains(got, "Hello") {
		t.Fatalf("render = %q, want Hello", got)
	}
}

func TestTranscriptToolFinalizesAssistant(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("the answer"))
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "read file", Kind: acp.ToolKindRead, Status: acp.ToolStatusInProgress}))

	committed, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected the assistant block to commit")
	}
	if !strings.Contains(stripped(committed), "the answer") {
		t.Fatalf("committed = %q", stripped(committed))
	}
	if strings.Contains(stripped(committed), "read file") {
		t.Fatalf("pending tool committed too: %q", stripped(committed))
	}
	if !strings.Contains(stripped(tr.render()), "read file") {
		t.Fatal("expected the live tool block")
	}
}

func TestTranscriptCommitsOnlyPrefix(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "a", Title: "first", Status: acp.ToolStatusPending}))
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "b", Title: "second", Status: acp.ToolStatusPending}))
	tr.apply(toolUpdate(acp.ToolCallUpdate{ToolCallID: "b", Status: acp.ToolStatusCompleted}))

	if committed, ok := tr.commitPrefix(); ok {
		t.Fatalf("committed out of order: %q", stripped(committed))
	}
	if len(tr.blocks) != 2 {
		t.Fatalf("blocks = %d, want 2", len(tr.blocks))
	}

	tr.apply(toolUpdate(acp.ToolCallUpdate{ToolCallID: "a", Status: acp.ToolStatusCompleted}))
	committed, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected the finalized prefix")
	}
	text := stripped(committed)
	first := strings.Index(text, "first")
	second := strings.Index(text, "second")
	if first < 0 || second < 0 {
		t.Fatalf("committed = %q", text)
	}
	if first > second {
		t.Fatalf("order flipped: %q", text)
	}
}

func TestTranscriptTurnEndFinalizesExceptPendingTools(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(messageChunk("answer"))
	tr.apply(thoughtChunk("thinking"))
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "pending tool", Status: acp.ToolStatusInProgress}))
	tr.apply(core.Event{Type: eventTurnEnd, Data: agent.TurnEnd{}})

	committed, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected finalized blocks")
	}
	text := stripped(committed)
	if !strings.Contains(text, "answer") || !strings.Contains(text, "thinking") {
		t.Fatalf("committed = %q", text)
	}
	if strings.Contains(text, "pending tool") {
		t.Fatalf("pending tool committed: %q", text)
	}
	if !strings.Contains(stripped(tr.render()), "pending tool") {
		t.Fatal("pending tool should stay live")
	}
}

func TestTranscriptToolCollapseAndExpansion(t *testing.T) {
	lines := make([]string, 0, 10)
	for i := 1; i <= 10; i++ {
		lines = append(lines, fmt.Sprintf("line-%d", i))
	}
	raw, err := json.Marshal(strings.Join(lines, "\n"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "run", Status: acp.ToolStatusCompleted, RawOutput: raw}))

	collapsed := stripped(tr.render())
	if !strings.Contains(collapsed, "… 5 more lines (ctrl+o to expand)") {
		t.Fatalf("collapsed = %q", collapsed)
	}
	if !strings.Contains(collapsed, "line-1") || !strings.Contains(collapsed, "line-5") {
		t.Fatalf("collapsed missing preview: %q", collapsed)
	}
	if strings.Contains(collapsed, "line-6") {
		t.Fatalf("collapsed showed the full output: %q", collapsed)
	}

	tr.setOptions(renderOpts{expandTools: true})
	expanded := stripped(tr.render())
	if strings.Contains(expanded, "more lines") {
		t.Fatalf("expanded kept the hint: %q", expanded)
	}
	for _, want := range []string{"line-1", "line-2", "line-3", "line-4", "line-5", "line-6", "line-7", "line-8", "line-9", "line-10"} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded missing %s: %q", want, expanded)
		}
	}
}

func TestTranscriptHidesThinking(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(thoughtChunk("deep thought"))

	visible := stripped(tr.render())
	if !strings.Contains(visible, "deep thought") {
		t.Fatalf("visible = %q", visible)
	}
	tr.setOptions(renderOpts{hideThinking: true})
	hidden := stripped(tr.render())
	if !strings.Contains(hidden, "Thinking…") {
		t.Fatalf("hidden = %q", hidden)
	}
	if strings.Contains(hidden, "deep thought") {
		t.Fatalf("hidden leaked the thinking text: %q", hidden)
	}
}

func TestTranscriptNoticeLevels(t *testing.T) {
	cases := []struct {
		event core.Event
		level string
		text  string
	}{
		{core.Event{Type: eventError, Data: agent.ErrorData{Message: "boom"}}, "error", "boom"},
		{core.Event{Type: eventUINotify, Data: map[string]any{"level": "warning", "message": "careful"}}, "warning", "careful"},
		{core.Event{Type: eventUINotify, Data: map[string]any{"level": "info", "message": "noted"}}, "info", "noted"},
	}
	for _, tc := range cases {
		tr := newTestTranscript()
		tr.apply(tc.event)
		if len(tr.blocks) != 1 {
			t.Fatalf("%s: blocks = %d", tc.text, len(tr.blocks))
		}
		block := tr.blocks[0]
		if block.level != tc.level || !block.final {
			t.Fatalf("%s: block = %#v", tc.text, block)
		}
		if !strings.Contains(stripped(tr.render()), tc.text) {
			t.Fatalf("%s: render = %q", tc.text, stripped(tr.render()))
		}
	}
}

func TestTranscriptStageUpdateNotice(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(core.Event{Type: eventStageUpdate, Data: map[string]any{"stage": 2, "name": "Implement", "live": true}})
	got := stripped(tr.render())
	if !strings.Contains(got, "── Stage: Implement ──") {
		t.Fatalf("render = %q", got)
	}
}

func TestTranscriptPushUserCommitsImmediately(t *testing.T) {
	tr := newTestTranscript()
	tr.pushUser("hello **world**")
	committed, ok := tr.commitPrefix()
	if !ok {
		t.Fatal("expected the user block to commit")
	}
	if !strings.Contains(stripped(committed), "hello") {
		t.Fatalf("committed = %q", stripped(committed))
	}
	if tr.empty() != true {
		t.Fatal("expected no live blocks")
	}
}

func TestNoticeMarkers(t *testing.T) {
	tr := newTestTranscript()
	tr.pushNotice("info", "one")
	tr.pushNotice("success", "two")
	tr.pushNotice("warning", "three")
	tr.pushNotice("error", "four")
	view := stripped(tr.render())
	for _, want := range []string{"• one", "✓ two", "! three", "✗ four"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
	if tr.blocks[0].text != "one" || tr.blocks[1].text != "two" {
		t.Fatalf("blocks = %#v", tr.blocks)
	}
}

func TestNoticeContinuationIndent(t *testing.T) {
	tr := newTestTranscript()
	tr.pushNotice("info", "first\nsecond")
	view := stripped(tr.render())
	if !strings.Contains(view, "• first\n  second") {
		t.Fatalf("view = %q", view)
	}
	if tr.blocks[0].text != "first\nsecond" {
		t.Fatalf("text = %q", tr.blocks[0].text)
	}
}

func TestTranscriptToolBodyMatchesRawOutputOnce(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "i need you to check for bugs"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{
		ToolCallID: "1",
		Title:      "read",
		Status:     acp.ToolStatusCompleted,
		Content: []acp.ToolCallContent{{
			Type:    "content",
			Content: &acp.ContentBlock{Type: "text", Text: "i need you to check for bugs"},
		}},
		RawOutput: raw,
	}))
	got := stripped(tr.render())
	if count := strings.Count(got, "i need you to check for bugs"); count != 1 {
		t.Fatalf("body rendered %d times: %q", count, got)
	}
}

func TestTranscriptRawOutputPartsDeduped(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "same text", "stdout": "same text"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "read", Status: acp.ToolStatusCompleted, RawOutput: raw}))
	got := stripped(tr.render())
	if count := strings.Count(got, "same text"); count != 1 {
		t.Fatalf("body rendered %d times: %q", count, got)
	}
}

func TestTranscriptRawOutputContainedPartDeduped(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "full text here", "stdout": "full text"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "read", Status: acp.ToolStatusCompleted, RawOutput: raw}))
	got := stripped(tr.render())
	if !strings.Contains(got, "full text here") || strings.Contains(got, "full text\n") {
		t.Fatalf("contained part kept: %q", got)
	}
}

func TestTranscriptToolIDLessStartThenUpdate(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "the result"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{Title: "Run mcp_workflow_workflow_read", Status: acp.ToolStatusPending}))
	tr.apply(toolUpdate(acp.ToolCallUpdate{ToolCallID: "t1", Status: acp.ToolStatusCompleted, RawOutput: raw}))
	if len(tr.blocks) != 1 {
		t.Fatalf("blocks = %d, want 1", len(tr.blocks))
	}
	if tr.blocks[0].tool.ToolCallID != "t1" {
		t.Fatalf("adopted id = %q", tr.blocks[0].tool.ToolCallID)
	}
	if count := strings.Count(stripped(tr.render()), "the result"); count != 1 {
		t.Fatalf("body rendered %d times", count)
	}
}

func TestTranscriptDistinctToolIDsStaySeparate(t *testing.T) {
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "a", Title: "first", Status: acp.ToolStatusPending}))
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "b", Title: "second", Status: acp.ToolStatusPending}))
	if len(tr.blocks) != 2 {
		t.Fatalf("blocks = %d, want 2", len(tr.blocks))
	}
	if tr.blocks[0].tool.ToolCallID != "a" || tr.blocks[1].tool.ToolCallID != "b" {
		t.Fatalf("blocks = %#v", tr.blocks)
	}
}

func TestTranscriptRawOutputOnlyBody(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"output": "only raw"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tr := newTestTranscript()
	tr.apply(toolEvent(acp.ToolCallUpdate{ToolCallID: "1", Title: "read", Status: acp.ToolStatusCompleted, RawOutput: raw}))
	if !strings.Contains(stripped(tr.render()), "only raw") {
		t.Fatalf("render = %q", stripped(tr.render()))
	}
}
