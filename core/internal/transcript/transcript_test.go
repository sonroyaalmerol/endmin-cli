package transcript

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
)

func TestReplyClosesWhenTheNextItemComes(t *testing.T) {
	var recorded []Item
	l := &Log{Record: func(item Item) { recorded = append(recorded, item) }}
	l.Add(Item{Kind: Asked, Text: "your opinion?"})
	l.Say("Split the ")
	l.Say("scheduler.")
	l.Add(Item{Kind: Asked, Text: "implement all that"})
	l.Say("Starting.")
	l.EndReply()
	l.EndReply()
	got := make([]string, 0, len(recorded))
	for _, item := range recorded {
		got = append(got, string(item.Kind)+":"+item.Text)
	}
	want := "asked:your opinion?|answered:Split the scheduler.|asked:implement all that|answered:Starting."
	if strings.Join(got, "|") != want {
		t.Fatalf("recorded %q, want %q", got, want)
	}
	if len(l.Items()) != 4 {
		t.Fatalf("items = %+v", l.Items())
	}
}

func TestLastRunIsTheRunThatEndedLast(t *testing.T) {
	var l Log
	if _, ok := l.LastRun(); ok {
		t.Fatal("an empty log has no run")
	}
	l.Add(Item{Kind: Started, Workflow: "coding", RunID: "run-a"})
	if _, ok := l.LastRun(); ok {
		t.Fatal("a run still going has not ended")
	}
	l.Add(Item{Kind: Ended, Workflow: "coding", RunID: "run-a", Outcome: "done", Text: "findings"})
	l.Add(Item{Kind: Asked, Text: "go ahead"})
	if run, ok := l.LastRun(); !ok || run.RunID != "run-a" {
		t.Fatalf("last run = %+v, %v", run, ok)
	}
}

func TestRenderKeepsTheNewestWholeAndSavesTheRest(t *testing.T) {
	spill.Use(spill.Dir(t.TempDir()))
	var l Log
	for i := range 40 {
		l.Add(Item{Kind: Asked, Text: fmt.Sprintf("request %d %s", i, strings.Repeat("r", 4000))})
	}
	l.Add(Item{Kind: Ended, Workflow: "coding", RunID: "run-b", Outcome: "done", Text: "the report"})
	text := l.Render()
	if !strings.Contains(text, "request 39 ") || !strings.Contains(text, "the report") || !strings.Contains(text, "request 0 ") {
		t.Fatalf("render lost the newest or the oldest items")
	}
	if len(text) > Budget+1<<10 {
		t.Fatalf("render is %d bytes, over the budget %d", len(text), Budget)
	}
	path := regexp.MustCompile("saved at `([^`]+)`").FindStringSubmatch(text)
	if path == nil {
		t.Fatalf("the cut does not say where the rest is")
	}
	whole, err := os.ReadFile(path[1])
	if err != nil || !strings.Contains(string(whole), "request 10 ") {
		t.Fatalf("the older items were not saved whole: %v", err)
	}
}

func TestRenderIsEmptyBeforeAnything(t *testing.T) {
	var l Log
	if l.Render() != "" {
		t.Fatal("nothing happened, so nothing to render")
	}
}
