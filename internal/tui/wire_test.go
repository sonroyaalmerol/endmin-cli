package tui

import (
	"context"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// TestEventsFromADaemonDecodeLikeTheirOwn runs a run through the fake agent
// and checks that every event it published reads the same in the terminal
// after a trip over the wire as it does in the process that made it.
func TestEventsFromADaemonDecodeLikeTheirOwn(t *testing.T) {
	starter := testkit.NewACPHost()
	script, errs := testkit.ProbeScript(5*time.Millisecond, "call-exec", starter)
	script.MessageChunks = []string{"Look", "ing at it"}
	script.ThoughtChunks = []string{"hmm"}
	script.PlanEntries = []acp.PlanEntry{{Content: "read", Status: "pending", Priority: "high"}}
	script.ToolCalls = []acp.ToolCall{{ToolCallID: "t1", Title: "read a file", Kind: acp.ToolKindRead, Status: "completed"}}
	starter.SetScript(script)
	c, err := core.New(core.WithAgentDir(t.TempDir()), core.WithStarter(starter.Starter()), core.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	run, err := c.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	var history []core.Event
	testkit.WaitFor(t, 20*time.Second, func() bool {
		var sub *core.Subscription
		history, sub = run.Attach()
		sub.Unsubscribe()
		return seenAll(history, eventPermissionRequest, eventToolCall, eventPlan, eventMessageChunk, eventThoughtChunk, eventStageUpdate)
	}, "a run with every kind of event")
	if err := errs.First(); err != nil {
		t.Fatal(err)
	}
	for _, event := range history {
		data, err := wire.Marshal(event)
		if err != nil {
			t.Fatalf("encode %s: %v", event.Type, err)
		}
		var sent wire.Event
		if err := wire.Unmarshal(data, &sent); err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		got, want := decode(sent.Core()), decode(event)
		if raw, ok := want.(rawEventData); ok {
			// The terminal reads nothing from these; only their type counts.
			if gotRaw, ok := got.(rawEventData); ok && gotRaw.Type == raw.Type {
				continue
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s over the wire = %#v\nwant %#v", event.Type, got, want)
		}
	}
}

func seenAll(events []core.Event, kinds ...string) bool {
	seen := map[string]bool{}
	for _, event := range events {
		seen[event.Type] = true
	}
	for _, kind := range kinds {
		if !seen[kind] {
			return false
		}
	}
	return true
}
