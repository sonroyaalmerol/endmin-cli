package agent_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
)

func TestCancelResolvesPendingPermission(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.CancelGrace = 2 * time.Second
	})
	session := newSession(t, rt)
	script := permissionScript()
	script.Delay = 10 * time.Second
	fake.SetScript(script)
	sub := rt.Subscribe()
	t.Cleanup(func() { sub.Unsubscribe() })
	type result struct {
		stop acp.StopReason
		err  error
	}
	results := make(chan result, 1)
	go func() {
		stop, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")})
		results <- result{stop: stop, err: err}
	}()
	waitEvent(t, sub, agent.EventPermissionRequest, 2*time.Second)
	if err := session.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := <-results
	if out.err != nil {
		t.Fatal(out.err)
	}
	if out.stop != acp.StopCancelled {
		t.Fatalf("stop reason = %q", out.stop)
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].Outcome != acp.PermissionCancelled {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	waitState(t, session, agent.StateIdle)
	if !fake.HasCall(acp.MethodSessionCancel) {
		t.Fatal("session/cancel not sent")
	}
	resolved := waitEvent(t, sub, agent.EventPermissionResolved, time.Second)
	data, ok := resolved.Data.(agent.PermissionResolved)
	if !ok || !data.Cancelled {
		t.Fatalf("resolved = %+v", resolved.Data)
	}
	event := waitEvent(t, sub, agent.EventTurnEnd, time.Second)
	end, ok := event.Data.(agent.TurnEnd)
	if !ok || end.StopReason != acp.StopCancelled {
		t.Fatalf("turn end = %+v", event.Data)
	}
}

func TestCancelGraceExpiryKillsProcess(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.CancelGrace = 50 * time.Millisecond
	})
	session := newSession(t, rt)
	fake.SetScript(acptest.Script{IgnoreCancel: true, Delay: 10 * time.Second})
	type result struct {
		stop acp.StopReason
		err  error
	}
	results := make(chan result, 1)
	go func() {
		stop, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("long")})
		results <- result{stop: stop, err: err}
	}()
	waitState(t, session, agent.StateRunning)
	if err := session.Cancel(context.Background()); !errors.Is(err, agent.ErrCancelTimeout) {
		t.Fatalf("error = %v", err)
	}
	waitState(t, session, agent.StateFailed)
	out := <-results
	if out.err == nil {
		t.Fatal("expected prompt error after process kill")
	}
}

func TestCancelWhenIdleIsNoop(t *testing.T) {
	rt, _ := newRuntime(t, nil)
	session := newSession(t, rt)
	if err := session.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if session.State() != agent.StateIdle {
		t.Fatalf("state = %s", session.State())
	}
}
