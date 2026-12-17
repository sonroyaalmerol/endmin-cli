package webui

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/cborx"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// TestPagesShowRunsStartedElsewhere starts a run as the terminal does,
// straight on the Core, and finds it on the pages with what it did.
func TestPagesShowRunsStartedElsewhere(t *testing.T) {
	env := newLiveEnv(t, testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"Looking ", "around"}})
	run, err := env.core.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: env.repo})
	if err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool {
		rec, ok := env.server.store.get(run.ID())
		return ok && strings.Contains(rec.taskText(), "Ship the parser rewrite")
	}, "the pages to adopt the run")
	page := ""
	testkit.WaitFor(t, 10*time.Second, func() bool {
		page = get(t, env.server, "/workspace/"+url.PathEscape(run.ID()), nil).Body.String()
		return strings.Contains(page, "Looking around")
	}, "the run's reply on its page")
	if !strings.Contains(page, "Ship the parser rewrite") {
		t.Fatal("the run's page does not show its task")
	}
}

func TestEventsRestoredFromDiskReadLikeLiveOnes(t *testing.T) {
	live := core.Event{Type: eventUserMessage, Data: map[string]any{"text": "hello", "kind": "steer"}}
	raw, err := cborx.Marshal(live.Data)
	if err != nil {
		t.Fatal(err)
	}
	restored := core.Event{Type: eventUserMessage, Data: cborx.Raw(raw)}
	if got, want := decodeEvent(restored), decodeEvent(live); got != want {
		t.Fatalf("restored event = %#v, want %#v", got, want)
	}
}
