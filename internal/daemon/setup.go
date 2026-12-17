package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
)

var errNoSetup = errors.New("the daemon sets nothing up")

// SetupChanged tells frontends that the setup moved on.
func (s *Server) SetupChanged() { s.hub.kick(wire.TopicSetup, "") }

func (c *conn) handleSetup(ctx context.Context, frame wire.Frame) (any, error) {
	engine := c.s.opts.Setup
	if engine == nil {
		return nil, errNoSetup
	}
	p, err := decode[wire.SetupParams](frame)
	if err != nil {
		return nil, err
	}
	switch frame.Method {
	case wire.SetupStart:
		return struct{}{}, engine.Start(p.Step)
	case wire.SetupAnswer:
		return struct{}{}, engine.Answer(p.Step, p.Question, p.Value)
	case wire.SetupLeave:
		return struct{}{}, engine.Leave(p.Step, false)
	case wire.SetupSkip:
		return struct{}{}, engine.Leave(p.Step, true)
	case wire.SetupSeen:
		return struct{}{}, engine.Seen()
	}
	return nil, fmt.Errorf("no method %q", frame.Method)
}

// handleGit signs git in for a program of this machine; a frontend on
// another one has no business with the passwords.
func (c *conn) handleGit(ctx context.Context, frame wire.Frame) (any, error) {
	credentials := c.s.opts.Git
	if credentials == nil {
		return nil, errNoSetup
	}
	if !c.local {
		return nil, errors.New("only this machine's git is signed in")
	}
	p, err := decode[wire.GitCredential](frame)
	if err != nil {
		return nil, err
	}
	if frame.Method == wire.GitRefused {
		return struct{}{}, credentials.Refused(ctx, p.Host, p.Password)
	}
	user, password, err := credentials.Get(ctx, p.Host, p.Repository)
	if err != nil {
		return nil, err
	}
	return wire.GitCredential{Host: p.Host, User: user, Password: password}, nil
}
