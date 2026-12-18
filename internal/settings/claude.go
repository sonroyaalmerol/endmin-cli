package settings

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// claudeOAuth signs in to the Claude subscription with the code the browser
// callback page shows.
type claudeOAuth struct {
	s       *ConfigService
	attempt *anthropic.SignIn
	account string
}

func (*claudeOAuth) Name() string  { return spec.ProviderClaudeOAuth }
func (*claudeOAuth) Label() string { return "Claude subscription" }
func (*claudeOAuth) Todo() (string, bool) {
	return "Sign in there, copy the code it shows and paste it here.", false
}

func (l *claudeOAuth) For(account string) SignIn {
	bound := *l
	bound.account = account
	return &bound
}

func (l *claudeOAuth) Start(context.Context) (string, error) {
	client := anthropic.OAuth{Doer: l.s.Doer}
	var link string
	l.attempt, link = client.Start()
	return link, nil
}

func (l *claudeOAuth) Complete(ctx context.Context, code string) (SignedIn, error) {
	if l.attempt == nil {
		return SignedIn{}, fmt.Errorf("%w: no sign-in was started", anthropic.ErrDenied)
	}
	exchange, cancel := context.WithTimeout(ctx, signInWait)
	defer cancel()
	grant, err := l.attempt.Complete(exchange, code)
	if err != nil {
		return SignedIn{}, err
	}
	if err := l.s.Store.SetGrant(spec.ProviderClaudeOAuth, l.account, grant); err != nil {
		return SignedIn{}, err
	}
	return SignedIn{}, nil
}

func (*claudeOAuth) Explain(err error) string {
	switch {
	case errors.Is(err, anthropic.ErrDenied):
		return "Anthropic turned this sign-in down or did not take the code; start again with /login claude-oauth."
	case errors.Is(err, anthropic.ErrOtherSignIn):
		return "This belongs to a different sign-in attempt; start again with /login claude-oauth."
	case errors.Is(err, auth.ErrEnded):
		return "Anthropic no longer takes this code; start again with /login claude-oauth."
	case errors.Is(err, context.DeadlineExceeded):
		return "Anthropic did not answer in time."
	}
	return err.Error()
}

// claudeOAuthToken signs in with an existing Claude OAuth token.
type claudeOAuthToken struct {
	s       *ConfigService
	account string
}

func (*claudeOAuthToken) Name() string  { return spec.ProviderClaudeOAuth + "-token" }
func (*claudeOAuthToken) Label() string { return "Claude OAuth token" }
func (*claudeOAuthToken) Todo() (string, bool) {
	return "Paste an existing Claude OAuth token (sk-ant-oat…). /login claude-oauth offers both ways.", true
}

func (*claudeOAuthToken) Start(context.Context) (string, error) { return "https://claude.ai/", nil }

func (l *claudeOAuthToken) For(account string) SignIn {
	bound := *l
	bound.account = account
	return &bound
}

func (l *claudeOAuthToken) Complete(_ context.Context, code string) (SignedIn, error) {
	token := strings.TrimSpace(code)
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return SignedIn{}, fmt.Errorf("%w: it is not a single token", anthropic.ErrDenied)
	}
	if err := l.s.LoginAccount(spec.ProviderClaudeOAuth, l.account, token); err != nil {
		return SignedIn{}, err
	}
	return SignedIn{}, nil
}

func (*claudeOAuthToken) Explain(err error) string {
	if errors.Is(err, anthropic.ErrDenied) {
		return "This does not look like a Claude OAuth token: it must start with sk-ant-oat and have no spaces. Copy it again."
	}
	return err.Error()
}
