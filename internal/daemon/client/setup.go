package client

import (
	"context"

	"github.com/sonroyaalmerol/endmin-cli/internal/comeback"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/setup"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui"
)

// Setup is what the daemon sets up with the user. All of it is the daemon's:
// this only holds what it last said and hands on answers.
func (c *Client) Setup() tui.Setup { return setupView{c} }

type setupView struct{ c *Client }

func (v setupView) Status() setup.Status { return held[setup.Status](v.c, wire.TopicSetup, "") }

func (v setupView) Changes() <-chan struct{} { return v.c.setupMoved }

func (v setupView) Start(step string) { v.c.Go(wire.SetupStart, wire.SetupParams{Step: step}, nil) }

func (v setupView) Answer(step, question, value string) {
	v.c.Go(wire.SetupAnswer, wire.SetupParams{Step: step, Question: question, Value: value}, nil)
}

func (v setupView) Leave(step string) { v.c.Go(wire.SetupLeave, wire.SetupParams{Step: step}, nil) }

func (v setupView) Skip(step string) { v.c.Go(wire.SetupSkip, wire.SetupParams{Step: step}, nil) }

func (v setupView) Seen() { v.c.Go(wire.SetupSeen, wire.SetupParams{}, nil) }

// Opened catches the browser when a sign-in sends it back to this machine
// though the daemon, which waits for it, is on another.
func (v setupView) Opened(ctx context.Context, step string, q setup.Question) {
	if v.c.Local() || q.Kind != setup.Link {
		return
	}
	back, err := comeback.ListenFor(ctx, q.URL, "your account")
	if err != nil {
		return // this page does not come back
	}
	v.c.wg.Go(func() {
		if came, err := back.Wait(ctx); err == nil {
			v.Answer(step, q.ID, came)
		}
	})
}

// GitCredential signs git in to a host, asking the user when needed.
func (c *Client) GitCredential(ctx context.Context, host, repository string) (wire.GitCredential, error) {
	var out wire.GitCredential
	err := c.Call(ctx, wire.GitSignIn, wire.GitCredential{Host: host, Repository: repository}, &out)
	return out, err
}
