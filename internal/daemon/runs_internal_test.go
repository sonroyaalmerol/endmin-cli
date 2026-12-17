package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// TestMendTakesLostEventsFromTheHistory gives the forwarder a batch with
// events missing, as when a slow link let the subscription overflow, and
// checks it sends what was lost, once and in order.
func TestMendTakesLostEventsFromTheHistory(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 2 * time.Millisecond, MessageChunks: []string{"a", "b", "c", "d"}})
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
	testkit.WaitFor(t, 10*time.Second, func() bool {
		var sub *core.Subscription
		history, sub = run.Attach()
		sub.Unsubscribe()
		return len(history) > 6 && !run.Activity().Busy && time.Since(run.LastEvent()) > 300*time.Millisecond
	}, "a run that came to rest")
	cut := 2
	a := &attachment{run: run, sub: run.Subscribe(), last: history[cut].Seq}
	for _, event := range history[:cut+1] {
		a.stretch.Add(event)
	}
	defer a.sub.Unsubscribe()
	conn := &conn{}
	// The events right after the cut were lost; the next one came.
	got := conn.mend(a, []core.Event{history[cut+3]})
	want := wire.Join(wire.Missed(history, history[cut].Seq, a.stretch))
	if len(got) != len(want) {
		t.Fatalf("mended batch = %d events, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Seq != want[i].Seq || got[i].Type != want[i].Type {
			t.Fatalf("mended event %d = %s#%d, want %s#%d", i, got[i].Type, got[i].Seq, want[i].Type, want[i].Seq)
		}
	}
	if got[0].Seq != history[cut+1].Seq {
		t.Fatalf("mended batch starts at seq %d, want the first lost one, %d", got[0].Seq, history[cut+1].Seq)
	}
	// A whole batch goes as it came.
	whole := conn.mend(&attachment{run: run, sub: a.sub, last: history[cut].Seq}, []core.Event{history[cut+1]})
	if len(whole) != 1 || whole[0].Seq != history[cut+1].Seq {
		t.Fatalf("a whole batch was changed: %+v", whole)
	}
}
