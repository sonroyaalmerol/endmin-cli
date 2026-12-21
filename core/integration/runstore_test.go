package integration_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func newStoringCore(t *testing.T, dir string, starter *testkit.ACPHost) *core.Core {
	t.Helper()
	c, err := core.New(core.WithAgentDir(dir), core.WithStarter(starter.Starter()), core.WithRunStore(),
		core.WithLogger(slog.New(slog.DiscardHandler)), core.WithCancelGrace(500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestARunGoesOnInTheNextProcess(t *testing.T) {
	dir := t.TempDir()
	repo := testkit.GitRepo(t)
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"Look", "ing"}})
	first := newStoringCore(t, dir, starter)
	run, err := first.StartRun(context.Background(), core.Task{WorkflowType: core.TypeCoding, Text: "Ship the parser rewrite", Cwd: repo})
	if err != nil {
		t.Fatal(err)
	}
	waitEvent(t, run, 10*time.Second, "turn_end", eventType("turn_end"))
	run.SetTitle("parser")
	closed, err := first.StartRun(context.Background(), core.Task{Text: "Closed on purpose", Cwd: repo})
	if err != nil {
		t.Fatal(err)
	}
	waitEvent(t, closed, 10*time.Second, "turn_end", eventType("turn_end"))
	if err := closed.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	before, sub := run.Attach()
	sub.Unsubscribe()
	if err := first.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	second := newStoringCore(t, dir, starter)
	t.Cleanup(func() { _ = second.Close(context.Background()) })
	stored, err := second.StoredRuns()
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored runs = %d, want 2", len(stored))
	}
	restored, err := second.RestoreLive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 || restored[0].ID() != run.ID() {
		t.Fatalf("restored = %v, want only the run that was going on", restored)
	}
	again := restored[0]
	info := again.State().Info
	if gap := info.Started.Sub(run.Info().Started).Abs(); info.Text != "Ship the parser rewrite" || gap > time.Millisecond {
		t.Fatalf("info = %+v, want the run's own", info)
	}
	if again.Title() != "parser" {
		t.Fatalf("title = %q, want parser", again.Title())
	}
	after, sub := again.Attach()
	sub.Unsubscribe()
	if len(after) < len(before) {
		t.Fatalf("history after restore = %d events, want at least the %d before", len(after), len(before))
	}
	for i, event := range before {
		if after[i].Seq != event.Seq || after[i].Type != event.Type {
			t.Fatalf("event %d after restore = %s#%d, want %s#%d", i, after[i].Type, after[i].Seq, event.Type, event.Seq)
		}
	}
	if _, err := second.Restore(context.Background(), closed.ID()); err != nil {
		t.Fatalf("a run closed on purpose stays kept and restores on request: %v", err)
	}
}

func TestARestoredRunThatCannotReattachCarriesTheLostSessionOn(t *testing.T) {
	dir := t.TempDir()
	repo := testkit.GitRepo(t)
	starter := testkit.NewACPHost()
	starter.DisableResume()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"Reading the ", "parser now."}})
	first := newStoringCore(t, dir, starter)
	run, err := first.StartRun(context.Background(), core.Task{WorkflowType: core.TypeCoding, Text: "Ship the parser rewrite", Cwd: repo})
	if err != nil {
		t.Fatal(err)
	}
	waitEvent(t, run, 10*time.Second, "turn_end", eventType("turn_end"))
	if err := first.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	second := newStoringCore(t, dir, starter)
	t.Cleanup(func() { _ = second.Close(context.Background()) })
	before := starter.Fake()
	restored, err := second.RestoreLive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 {
		t.Fatalf("restored %d runs, want 1", len(restored))
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return starter.Fake() != before && len(starter.Fake().NewSessions()) > 0 }, "the new session")
	carried := false
	for _, session := range starter.Fake().NewSessions() {
		meta := session.Meta
		if meta != nil && meta.Antigravity != nil && meta.Antigravity.SystemPrompt != nil && strings.Contains(meta.Antigravity.SystemPrompt.Append, "Reading the parser now.") {
			carried = true
		}
	}
	if !carried {
		t.Fatal("no new session was given what the lost one said")
	}
}

// A user who went away stays away across a daemon restart, at the limit they
// chose, or the restored run would wait on them for every question.
func TestARestoredRunKeepsTheUserAway(t *testing.T) {
	dir := t.TempDir()
	repo := testkit.GitRepo(t)
	starter := testkit.NewACPHost()
	first := newStoringCore(t, dir, starter)
	run, err := first.StartRun(context.Background(), core.Task{WorkflowType: core.TypeCoding, Text: "Ship the parser rewrite", Cwd: repo})
	if err != nil {
		t.Fatal(err)
	}
	waitEvent(t, run, 10*time.Second, "turn_end", eventType("turn_end"))
	if err := run.FollowUp(context.Background(), "/afk medium"); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, run, 10*time.Second, "the away status", awayStatus("medium"))
	if err := first.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	second := newStoringCore(t, dir, starter)
	t.Cleanup(func() { _ = second.Close(context.Background()) })
	restored, err := second.RestoreLive(context.Background())
	if err != nil || len(restored) != 1 {
		t.Fatalf("restored = %v, %v", restored, err)
	}
	history, sub := restored[0].Attach()
	sub.Unsubscribe()
	added := history[len(history)-countAfterRestore(history):]
	if !slices.ContainsFunc(added, awayStatus("medium")) {
		waitEvent(t, restored[0], 10*time.Second, "the away status after the restore", awayStatus("medium"))
		added, sub = restored[0].Attach()
		sub.Unsubscribe()
	}
	told := 0
	for _, event := range added {
		if strings.Contains(fmt.Sprint(event.Data), "The model answers for you until") {
			told++
		}
	}
	if told > 1 {
		t.Fatalf("the user was told of the mode %d times, want only when they chose it", told)
	}
}

func awayStatus(limit string) func(core.Event) bool {
	return func(event core.Event) bool {
		return event.Type == "ui_status" && strings.Contains(fmt.Sprint(event.Data), "away (up to "+limit+" risk)")
	}
}

// countAfterRestore is how many events the restored run added, from its
// first session_start on.
func countAfterRestore(history []core.Event) int {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Type == "workflow_update" {
			return len(history) - i
		}
	}
	return 0
}
