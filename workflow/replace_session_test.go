package workflow

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestTurnReplacesFailedSession(t *testing.T) {
	f := newFixture(t, nil)
	f.fake.SetScript(acptest.Script{IgnoreCancel: true, Delay: 2 * time.Second})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 5*time.Second, func() bool { return f.fake.ActivePrompts() == 1 }, "the research prompt")
	abortCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := f.host.Abort(abortCtx); !errors.Is(err, agent.ErrCancelTimeout) {
		t.Fatalf("abort error = %v", err)
	}
	failed, err := f.host.sess.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 3*time.Second, func() bool { return failed.State() == agent.StateFailed }, "the failed session")
	acptest.WaitFor(t, 5*time.Second, func() bool { return f.host.IsIdle() }, "the aborted turn")
	before := len(f.fake.NewSessions())
	f.fake.SetScript(acptest.Script{})
	if err := f.host.turn(context.Background(), "continue the work"); err != nil {
		t.Fatalf("turn: %v", err)
	}
	if got := len(f.fake.NewSessions()); got <= before {
		t.Fatalf("sessions = %d, want a replacement after %d", got, before)
	}
	if !slices.Contains(acptest.PromptTexts(f.fake.Prompts()), "continue the work") {
		t.Fatalf("prompts = %v", acptest.PromptTexts(f.fake.Prompts()))
	}
	current, err := f.host.sess.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	if current.ID() == failed.ID() {
		t.Fatal("host kept prompting the failed session")
	}
	marker, ok := endminworkflow.StageMarker(f.host)
	if !ok {
		t.Fatal("no stage marker")
	}
	store, err := endminworkflow.Open(f.host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.AssertActive(marker, current.ID()); err != nil {
		t.Fatalf("stage not rebound to the replacement session: %v", err)
	}
}
