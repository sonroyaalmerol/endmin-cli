package away

import (
	"context"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type permissionHost struct {
	limit    risk.Level
	answered chan [2]string
}

func (h *permissionHost) Notify(string, string) {}

func (h *permissionHost) SetStatus(string, string) {}

func (h *permissionHost) Select(ctx context.Context, title string, options []string) (string, bool) {
	if risk.Of(ctx) > h.limit {
		return "", false
	}
	return options[0], true
}

func (h *permissionHost) Complete(context.Context, spec.CompleteRequest) (spec.CompleteResponse, error) {
	return spec.CompleteResponse{}, nil
}

func (h *permissionHost) Cwd() string { return "" }

func (h *permissionHost) Conversation() string { return "" }

func (h *permissionHost) LastRequest() (string, bool) { return "", false }

func (h *permissionHost) Models() []string { return nil }

func (h *permissionHost) CurrentModel() string { return "" }

func (h *permissionHost) Idle() bool { return true }

func (h *permissionHost) Spawn(fn func(ctx context.Context)) { fn(context.Background()) }

func (h *permissionHost) RespondPermission(requestID, option string) {
	h.answered <- [2]string{requestID, option}
}

func (h *permissionHost) Nudge(string) {}

func TestDeputyAnswersOpenPermissionPromptByItsRiskLimit(t *testing.T) {
	prompt := agent.PermissionPrompt{
		RequestID: "req-1",
		ToolCall:  acp.ToolCallUpdate{Title: "make", Kind: acp.ToolKindExecute},
		Options: []acp.PermissionOption{
			{OptionID: "once", Kind: acp.PermissionAllowOnce},
			{OptionID: "always", Kind: acp.PermissionAllowAlways},
			{OptionID: "no", Kind: acp.PermissionRejectOnce},
		},
	}
	host := &permissionHost{limit: risk.Medium, answered: make(chan [2]string, 4)}
	var d Deputy
	d.Bind(host, "secrets")
	d.Observe(agent.Event{Data: prompt})
	d.Switch(true, risk.Medium)
	if got := <-host.answered; got != [2]string{"req-1", "once"} {
		t.Fatalf("answered permission = %v, want req-1 allowed once because the model allowed a medium risk tool", got)
	}
	d.Switch(false, risk.Medium)
	host.limit = risk.Low
	d.Switch(true, risk.Low)
	if got := <-host.answered; got != [2]string{"req-1", "no"} {
		t.Fatalf("answered permission = %v, want req-1 rejected because a medium risk tool exceeds a low limit", got)
	}
}
