package core

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

func TestAReplayedWorkerStepKeepsOnlyTheGistOfLongText(t *testing.T) {
	long := strings.Repeat("a line of thought\n", 200)
	event := Event{Type: string(EventWorkerActivity), Data: worker.Activity{LoopEvent: toolloop.LoopEvent{Kind: toolloop.LoopThinking, Text: long}}}
	kept, ok := replayed(event)
	text := kept.Data.(worker.Activity).Text
	if !ok || len(text) > replayTextMax+8 || !strings.HasSuffix(text, "…") {
		t.Fatalf("kept %d bytes (ok %v), want at most about %d ending in …", len(text), ok, replayTextMax)
	}
	if event.Data.(worker.Activity).Text != long {
		t.Fatal("the live event was clipped too")
	}
	start := Event{Type: string(EventWorkerActivity), Data: worker.Activity{LoopEvent: toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Text: long}}}
	if kept, _ := replayed(start); kept.Data.(worker.Activity).Text != long {
		t.Fatal("a tool call's arguments were clipped")
	}
}

func TestAWidgetTickIsNotReplayedButItsClearingIs(t *testing.T) {
	if _, ok := replayed(Event{Type: string(EventUIWidget), Data: uiWidget{Key: "workers", Lines: []string{"⚙ Scout · 3s"}}}); ok {
		t.Fatal("a widget tick was kept")
	}
	if _, ok := replayed(Event{Type: string(EventUIWidget), Data: uiWidget{Key: "workers"}}); !ok {
		t.Fatal("the widget's clearing was dropped")
	}
}
