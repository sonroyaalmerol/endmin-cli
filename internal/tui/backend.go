package tui

import (
	"context"

	corepkg "github.com/sonroyaalmerol/endmin-cli/core"
)

type Backend interface {
	StartRun(ctx context.Context, task corepkg.Task) (Runner, error)
	Models(ctx context.Context) ([]corepkg.Model, error)
}

type Runner interface {
	Subscribe() *corepkg.Subscription
	Steer(ctx context.Context, text string) error
	FollowUp(ctx context.Context, text string) error
	ClearQueue(ctx context.Context) (corepkg.Queue, error)
	Abort(ctx context.Context) error
	RespondPermission(requestID, optionID string) error
	RespondUI(id, value string, ok bool) error
	SetModel(ctx context.Context, model string) error
	Unpin(ctx context.Context) error
	SetEffort(ctx context.Context, effort string) error
	State() corepkg.State
	Checkpoint() corepkg.Checkpoint
	Close(ctx context.Context) error
}

type coreBackend struct {
	core *corepkg.Core
}

func CoreBackend(c *corepkg.Core) Backend {
	return coreBackend{core: c}
}

func (b coreBackend) StartRun(ctx context.Context, task corepkg.Task) (Runner, error) {
	run, err := b.core.StartRun(ctx, task)
	if err != nil {
		return nil, err
	}
	return run, nil
}

func (b coreBackend) Models(ctx context.Context) ([]corepkg.Model, error) {
	return b.core.Models(ctx)
}

var _ Runner = (*corepkg.Run)(nil)
var _ Backend = coreBackend{}
