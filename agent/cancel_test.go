package agent_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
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
	if len(outcomes) != 1 || outcomes[0].Outcome != "cancelled" {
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

func TestSlowSubscriberDropsWithoutBlocking(t *testing.T) {
	bus := agent.NewBus(2)
	sub := bus.Subscribe()
	t.Cleanup(func() { sub.Unsubscribe() })
	for i := 0; i < 5; i++ {
		bus.Publish(agent.Event{Type: agent.EventMessageChunk})
	}
	if got := len(sub.Events()); got != 2 {
		t.Fatalf("buffered = %d", got)
	}
	if sub.Dropped() != 3 {
		t.Fatalf("dropped = %d", sub.Dropped())
	}
	<-sub.Events()
	<-sub.Events()
	bus.Publish(agent.Event{Type: agent.EventTurnEnd})
	select {
	case event := <-sub.Events():
		if event.Type != agent.EventTurnEnd {
			t.Fatalf("event = %s", event.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("event not delivered")
	}
}

func TestBusCloseClosesSubscribers(t *testing.T) {
	bus := agent.NewBus(1)
	sub := bus.Subscribe()
	bus.Close()
	if _, ok := <-sub.Events(); ok {
		t.Fatal("subscription not closed")
	}
	late := bus.Subscribe()
	if _, ok := <-late.Events(); ok {
		t.Fatal("late subscription not closed")
	}
	bus.Publish(agent.Event{Type: agent.EventError})
}
