package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestAttachReplaysWhatALateFrontendMissed(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	c := newCore(t, starter)
	watch := c.WatchRuns()
	defer watch.Unsubscribe()
	run, err := c.StartRun(context.Background(), core.Task{WorkflowType: core.TypeCoding, Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	waitEvent(t, run, 5*time.Second, "turn_end", eventType("turn_end"))

	history, sub := run.Attach()
	defer sub.Unsubscribe()
	seen := map[string]bool{}
	var last uint64
	for _, event := range history {
		if event.Seq <= last {
			t.Fatalf("history seq %d after %d", event.Seq, last)
		}
		last = event.Seq
		if event.RunID != run.ID() {
			t.Fatalf("history event run id = %q, want %q", event.RunID, run.ID())
		}
		seen[event.Type] = true
	}
	for _, kind := range []string{"stage_update", "turn_start", "turn_end"} {
		if !seen[kind] {
			t.Fatalf("history has no %s: %v", kind, seen)
		}
	}
	if info := run.State().Info; info.Text != "Ship the parser rewrite" || info.Cwd == "" || info.Started.IsZero() {
		t.Fatalf("info = %+v", info)
	}

	select {
	case notice := <-watch.Events():
		if notice != (core.RunNotice{Type: core.RunStarted, RunID: run.ID()}) {
			t.Fatalf("notice = %+v, want the run started", notice)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no notice for the started run")
	}
	if err := run.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case notice := <-watch.Events():
		if notice != (core.RunNotice{Type: core.RunClosed, RunID: run.ID()}) {
			t.Fatalf("notice = %+v, want the run closed", notice)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no notice for the closed run")
	}
}
