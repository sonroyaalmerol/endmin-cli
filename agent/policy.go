package agent

import (
	"context"
	"fmt"

	"github.com/sonroyaalmerol/snry-agy/acp"
)

type Verdict int

const (
	VerdictAllow Verdict = iota + 1
	VerdictReject
	VerdictDefer
)

type Decision struct {
	Verdict  Verdict
	OptionID string
	Reason   string
}

type PermissionRequest struct {
	SessionID string
	Request   acp.PermissionRequest
	Paths     []string
	Denied    []string
}

func (r PermissionRequest) Kind() string {
	return r.Request.ToolCall.Kind
}

func (r PermissionRequest) ToolCallID() string {
	return r.Request.ToolCall.ToolCallID
}

type PermissionPolicy interface {
	Decide(ctx context.Context, req PermissionRequest) (Decision, error)
}

type PolicyFunc func(ctx context.Context, req PermissionRequest) (Decision, error)

func (f PolicyFunc) Decide(ctx context.Context, req PermissionRequest) (Decision, error) {
	return f(ctx, req)
}

type Chain struct {
	policies []PermissionPolicy
}

func NewChain(policies ...PermissionPolicy) *Chain {
	return &Chain{policies: append([]PermissionPolicy(nil), policies...)}
}

func (c *Chain) Decide(ctx context.Context, req PermissionRequest) (Decision, error) {
	for _, policy := range c.policies {
		if policy == nil {
			continue
		}
		decision, err := policy.Decide(ctx, req)
		if err != nil {
			return Decision{}, err
		}
		switch decision.Verdict {
		case VerdictDefer:
			continue
		case VerdictAllow, VerdictReject:
			return decision, nil
		default:
			return Decision{}, fmt.Errorf("agent: invalid verdict %d", decision.Verdict)
		}
	}
	return Decision{Verdict: VerdictDefer}, nil
}

func selectOption(req PermissionRequest, decision Decision) (acp.PermissionOption, error) {
	if decision.OptionID != "" {
		option, ok := req.Request.Option(decision.OptionID)
		if !ok {
			return acp.PermissionOption{}, fmt.Errorf("%w: %s", ErrInvalidOption, decision.OptionID)
		}
		if decision.Verdict == VerdictAllow && !allowKind(option.Kind) {
			return acp.PermissionOption{}, fmt.Errorf("%w: %s is not an allow option", ErrInvalidOption, decision.OptionID)
		}
		if decision.Verdict == VerdictReject && !rejectKind(option.Kind) {
			return acp.PermissionOption{}, fmt.Errorf("%w: %s is not a reject option", ErrInvalidOption, decision.OptionID)
		}
		return option, nil
	}
	if decision.Verdict == VerdictAllow {
		for _, option := range req.Request.Options {
			if option.Kind == acp.PermissionAllowOnce {
				return option, nil
			}
		}
		return acp.PermissionOption{}, fmt.Errorf("%w: no allow_once option offered", ErrNoOption)
	}
	if option, ok := req.Request.RejectOption(); ok {
		return option, nil
	}
	return acp.PermissionOption{}, fmt.Errorf("%w: no reject option offered", ErrNoOption)
}

func allowKind(kind string) bool {
	return kind == acp.PermissionAllowOnce || kind == acp.PermissionAllowAlways
}

func rejectKind(kind string) bool {
	return kind == acp.PermissionRejectOnce || kind == acp.PermissionRejectAlways
}
