package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
)

func TestReplyClosesWhenTheNextItemComes(t *testing.T) {
	var recorded []Item
	l := &Log{Record: func(item Item) { recorded = append(recorded, item) }}
	l.Add(Item{Kind: Asked, Text: "your opinion?"})
	l.Say("", "Split the ")
	l.Say("", "scheduler.")
	l.Add(Item{Kind: Asked, Text: "implement all that"})
	l.Say("", "Starting.")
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

func TestTheStackIsTheRunsStillOpen(t *testing.T) {
	var l Log
	l.Add(Item{Kind: Asked, Text: "add an integration test against postgres"})
	l.Add(Item{Kind: Started, Workflow: "coding", RunID: "c1", Text: "add the test"})
	l.Add(Item{Kind: Paused, RunID: "c1"})
	l.Add(Item{Kind: Started, Workflow: "ops", RunID: "o1", By: "c1", Why: "needs a database", Text: "start postgres"})
	if got := runs(l.Stack()); got != "c1,o1" {
		t.Fatalf("stack = %s", got)
	}
	l.Add(Item{Kind: Ended, Workflow: "ops", RunID: "o1", By: "c1", Outcome: "done", Text: "postgres at db:5432"})
	if got := runs(l.Stack()); got != "c1" {
		t.Fatalf("after the call returned: %s", got)
	}
	l.Add(Item{Kind: Ended, Workflow: "kube", By: "c1", Outcome: "blocked", Text: "no such workflow"})
	if got := runs(l.Stack()); got != "c1" {
		t.Fatalf("a call that never started changed the stack: %s", got)
	}
	l.Add(Item{Kind: Ended, Workflow: "coding", RunID: "c1", Outcome: "done", Text: "test added"})
	if got := l.Stack(); len(got) != 0 {
		t.Fatalf("everything ended, yet %v", got)
	}
	if last, ok := l.LastRun(); !ok || last.RunID != "c1" {
		t.Fatalf("last run home called = %+v", last)
	}
}

func TestAnItemKeepsItsArgsAndValueThroughJSON(t *testing.T) {
	item := Item{Kind: Ended, Workflow: "ops", RunID: "o1", Outcome: "done", Args: []byte(`{"target":"web1"}`), Value: []byte(`{"remaining":["x"]}`), Checks: []adapter.Check{{Command: "go test ./...", Passed: true}}, Before: &changes.Snapshot{Head: "abc", Prints: map[string]string{"a.go": "h1"}}}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var back Item
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if string(back.Args) != `{"target":"web1"}` || string(back.Value) != `{"remaining":["x"]}` || len(back.Checks) != 1 || back.Checks[0].Command != "go test ./..." || back.Before == nil || back.Before.Prints["a.go"] != "h1" {
		t.Fatalf("item after JSON = %+v; want its args, value, checks and snapshot back", back)
	}
}

func TestAnItemWrittenBeforeTheNewFieldsStillRestores(t *testing.T) {
	var old Item
	if err := json.Unmarshal([]byte(`{"kind":"started","workflow":"coding","runId":"c1","text":"add the test"}`), &old); err != nil {
		t.Fatal(err)
	}
	var l Log
	l.Seed([]Item{old})
	if got := runs(l.Stack()); got != "c1" {
		t.Fatalf("stack = %s; want the run that was open before the fields existed", got)
	}
	if old.Args != nil || old.Before != nil {
		t.Fatalf("item = %+v; want the new fields empty for an old item", old)
	}
}

// A run that ends takes the runs it called with it, as /stop all does.
func TestARunEndingClosesWhatItCalled(t *testing.T) {
	var l Log
	l.Add(Item{Kind: Started, Workflow: "ops", RunID: "o1"})
	l.Add(Item{Kind: Started, Workflow: "coding", RunID: "c1", By: "o1"})
	l.Add(Item{Kind: Ended, Workflow: "ops", RunID: "o1", Outcome: "stopped"})
	if got := l.Stack(); len(got) != 0 {
		t.Fatalf("stack = %v", got)
	}
}

func TestARunReadsOnlyItsOwnPart(t *testing.T) {
	var l Log
	l.Add(Item{Kind: Asked, Text: "home question"})
	l.Say("", "home answer")
	l.Add(Item{Kind: Started, Workflow: "ops", RunID: "o1", Text: "fix the crash on empty config", Context: "seen in the logs"})
	l.Say("o1", "The config loader panics; it needs a code fix.")
	l.Add(Item{Kind: Steered, Workflow: "ops", RunID: "o1", Text: "it is the staging box"})
	l.Add(Item{Kind: Paused, RunID: "o1", Text: "Systems worked on: staging."})
	l.Add(Item{Kind: Started, Workflow: "coding", RunID: "c1", By: "o1", Why: "the loader needs a fix", Text: "make the loader accept an empty config"})
	l.Say("c1", "coding chatter")
	l.Add(Item{Kind: Ended, Workflow: "coding", RunID: "c1", By: "o1", Outcome: "done", Text: "fixed in loader.go"})
	run := l.RenderRun("o1")
	for _, want := range []string{"fix the crash on empty config", "seen in the logs", "The config loader panics", "User: it is the staging box", "Systems worked on: staging.", "You called the coding workflow", "the loader needs a fix", "fixed in loader.go"} {
		if !strings.Contains(run, want) {
			t.Errorf("the run's part lacks %q:\n%s", want, run)
		}
	}
	for _, foreign := range []string{"home question", "home answer", "coding chatter"} {
		if strings.Contains(run, foreign) {
			t.Errorf("the run's part has %q, which is not its own", foreign)
		}
	}
	home := l.Render()
	if strings.Contains(home, "The config loader panics") || strings.Contains(home, "coding chatter") || strings.Contains(home, "Systems worked on") {
		t.Errorf("home reads the workflows' own words:\n%s", home)
	}
	if !strings.Contains(home, "called by run o1") || !strings.Contains(home, "fixed in loader.go") {
		t.Errorf("home does not see the call and how it ended:\n%s", home)
	}
	if l.RenderRun("nope") != "" || l.RenderRun("") != "" {
		t.Error("a run with no part renders something")
	}
}

func runs(items []Item) string {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.RunID
	}
	return strings.Join(ids, ",")
}

func TestMalformedLeaseEntriesDoNotBreakRestore(t *testing.T) {
	var l Log
	l.Seed([]Item{{Kind: LeaseStarted}, {Kind: LeaseEnded}, {Kind: Asked, Text: "continue"}})
	if !strings.Contains(l.Render(), "continue") {
		t.Fatal("lost conversation")
	}
}

func TestHomeSeesTypedReturns(t *testing.T) {
	l := new(Log)
	l.Add(Item{Kind: Ended, RunID: "run", Workflow: "build", Value: json.RawMessage(`{"artifact":"app"}`), Checks: []adapter.Check{{Command: "go test", Passed: true, Evidence: "ev-3"}}})
	for _, want := range []string{`"artifact":"app"`, "go test", "true", "ev-3"} {
		if !strings.Contains(l.Render(), want) {
			t.Errorf("missing %q in %s", want, l.Render())
		}
	}
}
