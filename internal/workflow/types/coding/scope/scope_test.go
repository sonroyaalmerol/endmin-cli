package scope

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func BenchmarkRecordCall(b *testing.B) {
	tr := Tracker{cfg: Config{Changes: func(adapter.ToolCallEvent) bool { return true }}}
	m := spec.Marker{ID: "run"}
	events := make([]adapter.ToolCallEvent, 64)
	for i := range events {
		events[i] = adapter.ToolCallEvent{ID: fmt.Sprint(i), ToolName: "edit", Input: map[string]any{"path": "main.go", "text": strings.Repeat("a", 8192)}}
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		tr.recordCall(m, events[i%len(events)], 4)
	}
}

func TestScopeSkipsReviewedChangesButKeepsNewEdits(t *testing.T) {
	tr := Tracker{cfg: Config{Changes: func(adapter.ToolCallEvent) bool { return true }}}
	m := spec.Marker{ID: "run"}
	record := func(id int, argv ...string) (scopeBatch, bool) {
		return tr.recordCall(m, adapter.ToolCallEvent{ID: fmt.Sprint(id), ToolName: "run_program", Input: map[string]any{"argv": argv}}, 1)
	}
	for i := range 3 {
		record(i, "cat", "main.go")
	}
	batch, due := record(3, "cp", "first", "main.go")
	if !due {
		t.Fatal("missed first edit")
	}
	record(4, "cp", "second", "main.go")
	if !tr.finishBatch(m, batch) {
		t.Fatal("unexpected stale verdict")
	}
	for i := 5; i < 7; i++ {
		record(i, "cat", "main.go")
	}
	batch, due = record(7, "cat", "main.go")
	if !due || strings.Contains(batch.summary, "first") || !strings.Contains(batch.summary, "second") {
		t.Fatalf("wrong next batch %+v", batch)
	}
	tr.finishBatch(m, batch)
	for i := 8; i < 16; i++ {
		if _, due := record(i, "sed", "-n", "1,50p", "internal/main.go"); due {
			t.Fatal("read-only calls triggered another check")
		}
	}
}

func TestScopeCallEntryClipsMultibyteArguments(t *testing.T) {
	entry := CallEntry(adapter.ToolCallEvent{ToolName: "edit", Input: map[string]any{"text": strings.Repeat("界", 300)}})
	if len([]rune(entry)) != scopeCallChars || !strings.HasSuffix(entry, "界") {
		t.Fatal(entry)
	}
}

func TestScopeDiscardsVerdictAfterStageRestart(t *testing.T) {
	tr := Tracker{cfg: Config{Changes: func(adapter.ToolCallEvent) bool { return true }}}
	m := spec.Marker{ID: "run"}
	var batch scopeBatch
	for i := range 4 {
		batch, _ = tr.recordCall(m, adapter.ToolCallEvent{ID: fmt.Sprint(i), ToolName: "edit"}, 1)
	}
	tr.turns = nil
	tr.recordCall(m, adapter.ToolCallEvent{ID: "new", ToolName: "edit"}, 1)
	if tr.finishBatch(m, batch) || len(tr.turns[m.ID].calls) != 1 {
		t.Fatal("stale verdict applied to restarted stage")
	}
}
