package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// claudeTokenAPI answers Claude OAuth token requests with a fixed reply.
type claudeTokenAPI struct {
	status int
	body   string
	got    map[string]string
}

func (c *claudeTokenAPI) Do(req *http.Request) (*http.Response, error) {
	c.got = map[string]string{}
	_ = json.NewDecoder(req.Body).Decode(&c.got)
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if c.body == "" {
		c.body = `{"access_token":"sk-ant-oat01-access","refresh_token":"refresh-1","expires_in":60}`
	}
	return &http.Response{StatusCode: c.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(c.body)), Request: req}, nil
}

func claudeState(t *testing.T, link string) string {
	t.Helper()
	at, err := url.Parse(link)
	if err != nil {
		t.Fatalf("link %q: %v", link, err)
	}
	if at.Scheme != "https" || at.Host != "claude.ai" || at.Path != "/oauth/authorize" {
		t.Fatalf("link = %q", link)
	}
	q := at.Query()
	if q.Get("client_id") != "9d1c250a-e61b-44d9-88ed-5944d1962f5e" || q.Get("code_challenge_method") != "S256" ||
		q.Get("response_type") != "code" || q.Get("redirect_uri") != "https://console.anthropic.com/oauth/code/callback" || q.Get("code_challenge") == "" {
		t.Fatalf("link = %q", link)
	}
	if q.Get("state") == "" {
		t.Fatalf("link has no state: %q", link)
	}
	return q.Get("state")
}

func TestClaudeOAuthSignInStoresTheGrant(t *testing.T) {
	s := newService(t)
	api := &claudeTokenAPI{}
	s.Doer = api
	login := way(t, s, spec.ProviderClaudeOAuth)
	if login.Label() != "Claude subscription" {
		t.Fatalf("label = %q", login.Label())
	}
	link, err := login.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state := claudeState(t, link)
	done, err := login.Complete(t.Context(), "the-code#"+state)
	if err != nil || done.Account != "" {
		t.Fatalf("done = %+v, err = %v", done, err)
	}
	if api.got["grant_type"] != "authorization_code" || api.got["code"] != "the-code" || api.got["state"] != state || api.got["code_verifier"] == "" {
		t.Fatalf("sent = %v", api.got)
	}
	if got, ok, err := s.Store.Secret(settings.ProviderSecretName(spec.ProviderClaudeOAuth)); err != nil || !ok || got != "sk-ant-oat01-access" {
		t.Fatalf("secret = %q, %v, %v", got, ok, err)
	}
	captured := make(chan auth.Grant, 1)
	settings.SetRenewer(t, spec.ProviderClaudeOAuth, func(_ context.Context, g auth.Grant) (auth.Grant, error) {
		captured <- g
		return auth.Grant{Access: "renewed", Refresh: g.Refresh, Expires: time.Now().Add(time.Hour)}, nil
	})
	if err := s.Store.Renew(t.Context(), spec.ProviderClaudeOAuth); err != nil {
		t.Fatal(err)
	}
	g := <-captured
	if g.Access != "sk-ant-oat01-access" || g.Refresh != "refresh-1" || time.Until(g.Expires) < 30*time.Second || time.Until(g.Expires) > 2*time.Minute {
		t.Fatalf("grant = %+v", g)
	}
}

func TestClaudeOAuthRejectsAStateFromAnotherAttempt(t *testing.T) {
	s := newService(t)
	s.Doer = &claudeTokenAPI{}
	login := way(t, s, spec.ProviderClaudeOAuth)
	if _, err := login.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err := login.Complete(t.Context(), "the-code#other")
	if err == nil || !strings.Contains(login.Explain(err), "different sign-in attempt") || !strings.Contains(login.Explain(err), "/login claude-oauth") {
		t.Fatalf("a wrong state: %v", err)
	}
}

func TestClaudeOAuthExplainsADeniedSignIn(t *testing.T) {
	s := newService(t)
	s.Doer = &claudeTokenAPI{status: http.StatusBadRequest, body: `{"error":"access_denied"}`}
	login := way(t, s, spec.ProviderClaudeOAuth)
	link, err := login.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = login.Complete(t.Context(), "the-code#"+claudeState(t, link))
	if err == nil || !strings.Contains(login.Explain(err), "turned this sign-in down") {
		t.Fatalf("a denied sign-in: %v", err)
	}
}

func TestClaudeOAuthExplainsAnEndedCode(t *testing.T) {
	s := newService(t)
	s.Doer = &claudeTokenAPI{status: http.StatusBadRequest, body: `{"error":"invalid_grant"}`}
	login := way(t, s, spec.ProviderClaudeOAuth)
	link, err := login.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = login.Complete(t.Context(), "the-code#"+claudeState(t, link))
	if err == nil || !errors.Is(err, auth.ErrEnded) || !strings.Contains(login.Explain(err), "no longer takes") {
		t.Fatalf("an ended code: %v", err)
	}
}

func TestClaudeOAuthCompleteBeforeStartExplains(t *testing.T) {
	s := newService(t)
	login := way(t, s, spec.ProviderClaudeOAuth)
	_, err := login.Complete(t.Context(), "the-code")
	if err == nil || !strings.Contains(login.Explain(err), "/login claude-oauth") {
		t.Fatalf("complete before start: %v", err)
	}
}

func TestClaudeOAuthTokenPasteStoresTheSecretAndDropsTheGrant(t *testing.T) {
	s := newService(t)
	login := way(t, s, spec.ProviderClaudeOAuth+"-token")
	if _, secret := login.Todo(); !secret {
		t.Fatal("the token shows while it is typed")
	}
	link, err := login.Start(t.Context())
	if err != nil || link != "https://claude.ai/" {
		t.Fatalf("link = %q, err = %v", link, err)
	}
	if err := s.Store.SetGrant(spec.ProviderClaudeOAuth, "", auth.Grant{Access: "old-access", Refresh: "old-refresh", Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := login.Complete(t.Context(), " sk-ant-oat01-pasted\n"); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Store.Secret(settings.ProviderSecretName(spec.ProviderClaudeOAuth)); err != nil || !ok || got != "sk-ant-oat01-pasted" {
		t.Fatalf("secret = %q, %v, %v", got, ok, err)
	}
	names, err := s.Store.SecretNames()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if name == "oauth/"+spec.ProviderClaudeOAuth+"/"+settings.DefaultAccount {
			t.Fatal("the old grant is still kept")
		}
	}
}

func TestAClaudeSignInBoundToWorkLeavesTheDefaultAccountUntouched(t *testing.T) {
	s := newService(t)
	s.Doer = &claudeTokenAPI{}
	login := way(t, s, spec.ProviderClaudeOAuth).For("work")
	link, err := login.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := login.Complete(t.Context(), "the-code#"+claudeState(t, link)); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Store.Secret(settings.AccountSecretName(spec.ProviderClaudeOAuth, "work")); err != nil || !ok || got != "sk-ant-oat01-access" {
		t.Fatalf("work secret = %q, %v, %v, want the new access token", got, ok, err)
	}
	if _, ok, err := s.Store.Secret(settings.AccountSecretName(spec.ProviderClaudeOAuth, settings.DefaultAccount)); err != nil || ok {
		t.Fatalf("default secret = %v, %v, want untouched and absent", ok, err)
	}
}

func TestClaudeOAuthTokenPasteRejectsANonToken(t *testing.T) {
	s := newService(t)
	login := way(t, s, spec.ProviderClaudeOAuth+"-token")
	_, err := login.Complete(t.Context(), "sk-ant-oat01 with space")
	if err == nil || !errors.Is(err, anthropic.ErrDenied) || !strings.Contains(login.Explain(err), "sk-ant-oat") {
		t.Fatalf("a token with a space: %v", err)
	}
	if _, err := login.Complete(t.Context(), "   "); err == nil || !errors.Is(err, anthropic.ErrDenied) {
		t.Fatalf("an empty token: %v", err)
	}
}
