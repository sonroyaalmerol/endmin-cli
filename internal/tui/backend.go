package tui

import (
	"context"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

type Backend interface {
	StartRun(ctx context.Context, task core.Task) (Runner, error)
	Models(ctx context.Context) ([]core.Model, error)
}

type Runner interface {
	Subscribe() *core.Subscription
	Steer(ctx context.Context, text string) error
	FollowUp(ctx context.Context, text string) error
	ClearQueue(ctx context.Context) (core.Queue, error)
	Abort(ctx context.Context) error
	RespondPermission(requestID, optionID string) error
	RespondUI(id, value string, ok bool) error
	SetModel(ctx context.Context, model string) error
	Unpin(ctx context.Context) error
	SetEffort(ctx context.Context, effort string) error
	State() core.State
	Checkpoint() core.Checkpoint
	Close(ctx context.Context) error
}

type coreBackend struct {
	core *core.Core
}

func CoreBackend(c *core.Core) Backend {
	return coreBackend{core: c}
}

func (b coreBackend) StartRun(ctx context.Context, task core.Task) (Runner, error) {
	run, err := b.core.StartRun(ctx, task)
	if err != nil {
		return nil, err
	}
	return run, nil
}

func (b coreBackend) Models(ctx context.Context) ([]core.Model, error) {
	return b.core.Models(ctx)
}

var _ Runner = (*core.Run)(nil)
var _ Backend = coreBackend{}
