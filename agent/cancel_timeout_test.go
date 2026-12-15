package agent_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestCancelTimeoutFailsOnlyTheStuckSession(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.CancelGrace = 50 * time.Millisecond
	})
	fake.SetScript(testkit.Script{IgnoreCancel: true, Delay: 10 * time.Second})
	stuck := newSession(t, rt)
	healthy := newSession(t, rt)

	type result struct {
		stop acp.StopReason
		err  error
	}
	results := make(chan result, 1)
	go func() {
		stop, err := stuck.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("long")})
		results <- result{stop: stop, err: err}
	}()
	waitState(t, stuck, agent.StateRunning)
	if err := stuck.Cancel(context.Background()); !errors.Is(err, agent.ErrCancelTimeout) {
		t.Fatalf("cancel error = %v, want ErrCancelTimeout", err)
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case out := <-results:
		if !errors.Is(out.err, agent.ErrCancelTimeout) {
			t.Fatalf("prompt error = %v, want ErrCancelTimeout", out.err)
		}
	case <-timer.C:
		t.Fatal("prompt did not return after the cancel timeout")
	}
	waitState(t, stuck, agent.StateFailed)
	if _, err := stuck.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("again")}); !errors.Is(err, agent.ErrClosed) {
		t.Fatalf("failed session prompt error = %v, want ErrClosed", err)
	}

	fake.SetScript(testkit.Script{})
	stop, err := healthy.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("short")})
	if err != nil {
		t.Fatalf("healthy prompt error = %v", err)
	}
	if stop != acp.StopEndTurn {
		t.Fatalf("healthy stop reason = %q", stop)
	}
	select {
	case <-fake.Conn().Done():
		t.Fatal("agent process was killed by the cancel timeout")
	default:
	}
	waitState(t, healthy, agent.StateIdle)
}

func TestCancelTimeoutLeavesRuntimeUsable(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.CancelGrace = 50 * time.Millisecond
	})
	fake.SetScript(testkit.Script{IgnoreCancel: true, Delay: 10 * time.Second})
	stuck := newSession(t, rt)
	go func() {
		_, _ = stuck.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("long")})
	}()
	waitState(t, stuck, agent.StateRunning)
	if err := stuck.Cancel(context.Background()); !errors.Is(err, agent.ErrCancelTimeout) {
		t.Fatalf("cancel error = %v, want ErrCancelTimeout", err)
	}
	fake.SetScript(testkit.Script{})
	replacement := newSession(t, rt)
	if _, err := replacement.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("next")}); err != nil {
		t.Fatalf("replacement prompt error = %v", err)
	}
}
