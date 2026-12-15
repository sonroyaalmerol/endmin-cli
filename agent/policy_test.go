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

func permissionScript() testkit.Script {
	return testkit.Script{
		Permission: &acp.PermissionRequest{
			ToolCall: acp.ToolCallUpdate{
				ToolCallID: "tc1",
				Kind:       acp.ToolKindEdit,
				Title:      "Edit a.txt",
				Locations:  []acp.ToolCallLocation{{Path: "a.txt"}},
			},
			Options: []acp.PermissionOption{
				{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
				{OptionID: "reject-once", Name: "Reject once", Kind: acp.PermissionRejectOnce},
			},
		},
	}
}

func TestChainOrder(t *testing.T) {
	var order []string
	first := agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
		order = append(order, "first")
		return agent.Decision{Verdict: agent.VerdictDefer}, nil
	})
	second := agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
		order = append(order, "second")
		return agent.Decision{Verdict: agent.VerdictAllow}, nil
	})
	third := agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
		order = append(order, "third")
		return agent.Decision{Verdict: agent.VerdictReject}, nil
	})
	decision, err := agent.NewChain(first, second, third).Decide(context.Background(), agent.PermissionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Verdict != agent.VerdictAllow {
		t.Fatalf("verdict = %d", decision.Verdict)
	}
	if len(order) != 2 || order[0] != "first" || order[1] != "second" {
		t.Fatalf("order = %v", order)
	}
}

func TestChainAllDefer(t *testing.T) {
	decision, err := agent.NewChain().Decide(context.Background(), agent.PermissionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Verdict != agent.VerdictDefer {
		t.Fatalf("verdict = %d", decision.Verdict)
	}
}

func TestPolicyAllowSelectsFirstAllowOnce(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.Policy = agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
			return agent.Decision{Verdict: agent.VerdictAllow}, nil
		})
	})
	session := newSession(t, rt)
	fake.SetScript(permissionScript())
	sub := rt.Subscribe()
	t.Cleanup(func() { sub.Unsubscribe() })
	if _, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")}); err != nil {
		t.Fatal(err)
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].Outcome != acp.PermissionSelected || outcomes[0].OptionID != "allow-once" {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	event := waitEvent(t, sub, agent.EventPermissionResolved, time.Second)
	resolved, ok := event.Data.(agent.PermissionResolved)
	if !ok || resolved.OptionID != "allow-once" || resolved.Kind != acp.PermissionAllowOnce {
		t.Fatalf("resolved = %+v", event.Data)
	}
}

func TestPolicyRejectSelectsRejectOption(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.Policy = agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
			return agent.Decision{Verdict: agent.VerdictReject}, nil
		})
	})
	session := newSession(t, rt)
	fake.SetScript(permissionScript())
	if _, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")}); err != nil {
		t.Fatal(err)
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].OptionID != "reject-once" {
		t.Fatalf("outcomes = %+v", outcomes)
	}
}

func TestPolicyInvalidOptionIsRejected(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.Policy = agent.PolicyFunc(func(_ context.Context, _ agent.PermissionRequest) (agent.Decision, error) {
			return agent.Decision{Verdict: agent.VerdictAllow, OptionID: "bogus"}, nil
		})
	})
	session := newSession(t, rt)
	fake.SetScript(permissionScript())
	if _, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")}); err == nil {
		t.Fatal("expected error for invalid option")
	}
	if outcomes := fake.Outcomes(); len(outcomes) != 0 {
		t.Fatalf("outcomes = %+v", outcomes)
	}
}

func TestPermissionTimeoutRejects(t *testing.T) {
	rt, fake := newRuntime(t, func(o *agent.Options) {
		o.PermissionTimeout = 50 * time.Millisecond
	})
	session := newSession(t, rt)
	fake.SetScript(permissionScript())
	sub := rt.Subscribe()
	t.Cleanup(func() { sub.Unsubscribe() })
	if _, err := session.Prompt(context.Background(), []acp.ContentBlock{acp.TextBlock("edit")}); err != nil {
		t.Fatal(err)
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].OptionID != "reject-once" {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	waitEvent(t, sub, agent.EventPermissionRequest, time.Second)
	resolved := waitEvent(t, sub, agent.EventPermissionResolved, time.Second)
	data, ok := resolved.Data.(agent.PermissionResolved)
	if !ok || data.OptionID != "reject-once" || data.Cancelled {
		t.Fatalf("resolved = %+v", resolved.Data)
	}
}

func TestRespondPermissionFlow(t *testing.T) {
	rt, fake := newRuntime(t, nil)
	session := newSession(t, rt)
	fake.SetScript(permissionScript())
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
	event := waitEvent(t, sub, agent.EventPermissionRequest, 2*time.Second)
	prompt, ok := event.Data.(agent.PermissionPrompt)
	if !ok {
		t.Fatalf("permission prompt = %+v", event.Data)
	}
	if prompt.RequestID == "" || prompt.ToolCall.ToolCallID != "tc1" || len(prompt.Options) != 2 {
		t.Fatalf("permission prompt = %+v", prompt)
	}
	if err := rt.RespondPermission(prompt.RequestID, "bogus"); !errors.Is(err, agent.ErrInvalidOption) {
		t.Fatalf("error = %v", err)
	}
	if err := rt.RespondPermission("missing", "allow-once"); !errors.Is(err, agent.ErrNotFound) {
		t.Fatalf("error = %v", err)
	}
	if err := rt.RespondPermission(prompt.RequestID, "allow-once"); err != nil {
		t.Fatal(err)
	}
	out := <-results
	if out.err != nil || out.stop != acp.StopEndTurn {
		t.Fatalf("result = %+v", out)
	}
	outcomes := fake.Outcomes()
	if len(outcomes) != 1 || outcomes[0].OptionID != "allow-once" {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	resolved := waitEvent(t, sub, agent.EventPermissionResolved, time.Second)
	data, ok := resolved.Data.(agent.PermissionResolved)
	if !ok || data.RequestID != prompt.RequestID || data.OptionID != "allow-once" {
		t.Fatalf("resolved = %+v", resolved.Data)
	}
}
