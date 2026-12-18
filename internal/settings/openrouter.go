package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/oauth2"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	openRouterAuth = "https://openrouter.ai/auth"
	openRouterKeys = "https://openrouter.ai/api/v1/auth/keys"
)

// openRouterLogin signs in to OpenRouter in the browser, which gives endmin
// an API key of the user's, one they can see and revoke on OpenRouter.
type openRouterLogin struct {
	s        *ConfigService
	verifier string
	back     *auth.Return
	// keys is where codes become keys; empty is OpenRouter's.
	keys    string
	account string
}

func (*openRouterLogin) Name() string  { return spec.ProviderOpenRouter }
func (*openRouterLogin) Label() string { return "OpenRouter" }
func (*openRouterLogin) Todo() (string, bool) {
	return "Sign in there and this goes on by itself. If the page cannot reach this machine, paste the address it ended at.", false
}
func (*openRouterLogin) Explain(err error) string { return err.Error() }

func (l *openRouterLogin) For(account string) SignIn {
	bound := *l
	bound.account = account
	return &bound
}

func (l *openRouterLogin) Start(ctx context.Context) (string, error) {
	l.verifier = oauth2.GenerateVerifier()
	back, redirect, err := auth.ListenAnywhere(ctx, "OpenRouter")
	if err != nil {
		// Nothing comes back here: the user pastes where the browser ended.
		back, redirect = nil, "http://localhost:3000/"
	}
	l.back = back
	query := url.Values{"callback_url": {redirect}, "code_challenge": {oauth2.S256ChallengeFromVerifier(l.verifier)}, "code_challenge_method": {"S256"}}
	return openRouterAuth + "?" + query.Encode(), nil
}

func (l *openRouterLogin) Wait(ctx context.Context) (string, error) {
	if l.back == nil {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return l.back.Wait(ctx)
}

func (l *openRouterLogin) Complete(ctx context.Context, came string) (SignedIn, error) {
	code := strings.TrimSpace(came)
	if at, err := url.Parse(code); err == nil && at.RawQuery != "" {
		code = at.Query().Get("code")
	}
	if code == "" {
		return SignedIn{}, errors.New("there is no code in it: paste the whole address the browser ended at")
	}
	key, err := l.exchange(ctx, code)
	if err != nil {
		return SignedIn{}, err
	}
	if err := l.s.LoginAccount(spec.ProviderOpenRouter, l.account, key); err != nil {
		return SignedIn{}, err
	}
	return SignedIn{Account: "OpenRouter"}, nil
}

func (l *openRouterLogin) exchange(ctx context.Context, code string) (key string, err error) {
	body, err := json.Marshal(map[string]string{"code": code, "code_verifier": l.verifier, "code_challenge_method": "S256"})
	if err != nil {
		return "", err
	}
	target := l.keys
	if target == "" {
		target = openRouterKeys
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	doer := l.s.Doer
	if doer == nil {
		doer = http.DefaultClient
	}
	resp, err := doer.Do(req)
	if err != nil {
		return "", fmt.Errorf("openrouter: %w", err)
	}
	defer base.JoinErr(&err, resp.Body.Close)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OpenRouter did not give a key: %s", resp.Status)
	}
	var answer struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.Key == "" {
		return "", errors.New("OpenRouter gave no key")
	}
	return answer.Key, nil
}
