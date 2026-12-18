package settings_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// cloudflareAPI answers a token with the accounts it reaches and, for those
// without models, with a refusal.
type cloudflareAPI struct {
	accounts string
	noModels bool
}

func (c cloudflareAPI) Do(req *http.Request) (*http.Response, error) {
	status, body := 200, `{"success":true,"result":`+c.accounts+`}`
	switch {
	case req.Header.Get("Authorization") != "Bearer good-token":
		status, body = 401, `{"success":false,"errors":[]}`
	case strings.Contains(req.URL.Path, "/ai/models/search") && c.noModels:
		status, body = 403, `{"success":false,"errors":[]}`
	case strings.Contains(req.URL.Path, "/ai/models/search"):
		body = `{"success":true,"result":[{"name":"@cf/moonshotai/kimi-k2.6","task":{"name":"Text Generation"}},{"name":"@cf/baai/bge","task":{"name":"Text Embeddings"}}]}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func way(t *testing.T, s *settings.ConfigService, name string) settings.OAuthLogin {
	t.Helper()
	for _, login := range s.OAuthLogins() {
		if login.Name() == name {
			return login
		}
	}
	t.Fatalf("there is no sign-in %s", name)
	return nil
}

type oauthHeaderAPI struct{ checked bool }

func (a *oauthHeaderAPI) Do(req *http.Request) (*http.Response, error) {
	ok := req.Header.Get("Authorization") == "Bearer sk-ant-oat01-abc" &&
		req.Header.Get("x-api-key") == "" &&
		req.Header.Get("anthropic-beta") == "claude-code-20250219,oauth-2025-04-20" &&
		strings.HasPrefix(req.Header.Get("User-Agent"), "claude-cli/")
	a.checked = ok
	status := http.StatusOK
	if !ok {
		status = http.StatusUnauthorized
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
}

func TestTryProviderShapesAClaudeOAuthToken(t *testing.T) {
	s := newService(t)
	api := &oauthHeaderAPI{}
	s.Doer = api
	if err := s.Login(spec.ProviderClaudeOAuth, "sk-ant-oat01-abc"); err != nil {
		t.Fatal(err)
	}
	if err := s.TryProvider(t.Context(), spec.ProviderClaudeOAuth); err != nil || !api.checked {
		t.Fatalf("TryProvider = %v, headers shaped = %v; want the OAuth headers and a pass", err, api.checked)
	}
}

func TestSigningInToCloudflareWithAToken(t *testing.T) {
	s := newService(t)
	s.Doer = cloudflareAPI{accounts: `[{"id":"acc1","name":"Me"}]`}
	login := way(t, s, "cloudflare-models")
	if _, secret := login.Todo(); !secret {
		t.Error("the token shows while it is typed")
	}
	if _, err := login.Complete(t.Context(), "bad-token"); err == nil || !strings.Contains(login.Explain(err), "refused this token") {
		t.Fatalf("a bad token: %v", err)
	}
	if ok, _ := s.Store.SecretStatus(settings.ProviderSecretName("cloudflare")); ok {
		t.Fatal("a bad token was kept")
	}
	done, err := login.Complete(t.Context(), " good-token\n")
	if err != nil || !strings.HasPrefix(done.Account, "Me (Cloudflare)") {
		t.Fatalf("%+v, %v", done, err)
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		t.Fatal(err)
	}
	provider, _ := spec.LookupProvider(cfg.Providers, "cloudflare")
	if provider.BaseURL != cloudflare.ModelsURL("acc1") || !provider.SupportsTools() {
		t.Fatalf("provider = %+v", provider)
	}
	models, err := s.Catalog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range models {
		if m.Provider == "cloudflare" {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) != 1 || ids[0] != "cloudflare/@cf/moonshotai/kimi-k2.6" {
		t.Fatalf("models = %q", ids)
	}
}

func TestAnAccountIsChosenAndAMissingPermissionIsNamed(t *testing.T) {
	s := newService(t)
	s.Doer = cloudflareAPI{accounts: `[{"id":"acc1","name":"Me"},{"id":"acc2","name":"Work"}]`, noModels: true}
	models, ops := way(t, s, "cloudflare-models"), way(t, s, "cloudflare-ops")
	done, err := models.Complete(t.Context(), "good-token")
	if err != nil || len(done.Choices) != 2 {
		t.Fatalf("%+v, %v", done, err)
	}
	if _, err := done.Choices[1].Pick(t.Context()); err == nil || !strings.Contains(models.Explain(err), "Workers AI: Read") {
		t.Fatalf("a token without models: %v", err)
	}
	if done, err = ops.Complete(t.Context(), "good-token"); err != nil {
		t.Fatal(err)
	}
	account, err := done.Choices[1].Pick(t.Context())
	if err != nil || !strings.Contains(account, "without its models") {
		t.Fatalf("%q, %v", account, err)
	}
	s.Doer = cloudflareAPI{accounts: `[]`}
	if _, err := ops.Complete(t.Context(), "good-token"); err == nil || !strings.Contains(ops.Explain(err), "Account Settings: Read") {
		t.Fatalf("no account: %v", err)
	}
}

func TestTheBrowserSignInNeedsAClient(t *testing.T) {
	s := newService(t)
	for _, login := range s.OAuthLogins() {
		if login.Name() == "cloudflare" {
			t.Fatal("it is offered without a client")
		}
	}
	if err := s.Store.Set(settings.CloudflareClientSetting, "client-1"); err != nil {
		t.Fatal(err)
	}
	login := way(t, s, "cloudflare")
	if _, ok := login.(settings.SelfReturning); !ok {
		t.Error("the user has to paste what the browser could bring back")
	}
}

func TestASignInIsRenewedBeforeItEnds(t *testing.T) {
	s := newService(t).Store
	name := settings.ProviderSecretName("cloudflare")
	calls := 0
	var fail error
	settings.SetRenewer(t, "cloudflare", func(_ context.Context, g cloudflare.Grant) (cloudflare.Grant, error) {
		calls++
		if fail != nil {
			return g, fail
		}
		return cloudflare.Grant{Access: "second", Refresh: g.Refresh + "+", Expires: time.Now().Add(time.Hour)}, nil
	})
	keys := llm.KeyResolver{Secrets: s}
	key := func() (string, error) { return keys.APIKey(t.Context(), "cloudflare") }
	if err := s.SetGrant("cloudflare", cloudflare.Grant{Access: "first", Refresh: "r", Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got, err := key(); got != "first" || err != nil || calls != 0 {
		t.Fatalf("%q, %v, %d renewals", got, err, calls)
	}
	ending := cloudflare.Grant{Access: "first", Refresh: "r", Expires: time.Now().Add(time.Minute)}
	if err := s.SetGrant("cloudflare", ending); err != nil {
		t.Fatal(err)
	}
	fail = errors.New("no network")
	if got, err := key(); got != "first" || err != nil {
		t.Fatalf("a token that still works is not used: %q, %v", got, err)
	}
	fail = nil
	if got, err := key(); got != "second" || err != nil {
		t.Fatalf("%q, %v", got, err)
	}
	ending.Expires = time.Now().Add(-time.Minute)
	if err := s.SetGrant("cloudflare", ending); err != nil {
		t.Fatal(err)
	}
	fail = cloudflare.ErrEnded
	if _, err := key(); err == nil || !strings.Contains(err.Error(), "/login cloudflare") {
		t.Fatalf("an ended sign-in: %v", err)
	}
	// A token by hand takes its place.
	if err := s.SetSecret(name, "by-hand"); err != nil {
		t.Fatal(err)
	}
	if got, err := key(); got != "by-hand" || err != nil {
		t.Fatalf("%q, %v", got, err)
	}
}
