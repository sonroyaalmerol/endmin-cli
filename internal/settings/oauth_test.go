package settings_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/cloudflare"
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

func way(t *testing.T, s *settings.ConfigService, name string) settings.SignIn {
	t.Helper()
	for _, login := range s.SignIns() {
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

func TestSignInToCloudflareWithAToken(t *testing.T) {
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
	for _, login := range s.SignIns() {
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

func TestSignInProviderMapsWaysToTheirAccountProvider(t *testing.T) {
	for name, want := range map[string]string{
		"cloudflare-models":  "cloudflare",
		"cloudflare":         "cloudflare",
		"claude-oauth-token": "claude-oauth",
		"claude-oauth":       "claude-oauth",
		"antigravity":        "antigravity",
		"openai":             "openai",
	} {
		if got := settings.SignInProvider(name); got != want {
			t.Errorf("SignInProvider(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestASignInIsRenewedBeforeItEnds(t *testing.T) {
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	s := settings.NewConfigService(store, dir, t.TempDir(), nil).Store
	name := settings.ProviderSecretName("cloudflare")
	calls := 0
	var fail error
	settings.SetRenewer(t, "cloudflare", func(_ context.Context, g cloudflare.Grant) (cloudflare.Grant, error) {
		calls++
		if fail != nil {
			return g, fail
		}
		return cloudflare.Grant{Access: "second-" + g.Refresh, Refresh: g.Refresh + "+", Expires: time.Now().Add(time.Hour)}, nil
	})
	keys := llm.KeyResolver{Secrets: s}
	key := func() (string, error) { return keys.APIKey(t.Context(), "cloudflare") }
	keyOn := func(account string) (string, error) {
		return keys.APIKey(llm.WithAccount(t.Context(), "cloudflare", account), "cloudflare")
	}
	if err := s.SetGrant("cloudflare", settings.DefaultAccount, cloudflare.Grant{Access: "first", Refresh: "r", Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrant("cloudflare", "work", cloudflare.Grant{Access: "work-first", Refresh: "w", Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got, err := key(); got != "first" || err != nil || calls != 0 {
		t.Fatalf("%q, %v, %d renewals", got, err, calls)
	}
	ending := cloudflare.Grant{Access: "first", Refresh: "r", Expires: time.Now().Add(time.Minute)}
	if err := s.SetGrant("cloudflare", settings.DefaultAccount, ending); err != nil {
		t.Fatal(err)
	}
	fail = errors.New("no network")
	if got, err := key(); got != "first" || err != nil {
		t.Fatalf("a token that still works is not used: %q, %v", got, err)
	}
	fail = nil
	if got, err := key(); got != "second-r" || err != nil {
		t.Fatalf("%q, %v", got, err)
	}
	ending.Expires = time.Now().Add(-time.Minute)
	if err := s.SetGrant("cloudflare", settings.DefaultAccount, ending); err != nil {
		t.Fatal(err)
	}
	fail = cloudflare.ErrEnded
	if _, err := key(); err == nil || !strings.Contains(err.Error(), "/login cloudflare") {
		t.Fatalf("an ended sign-in: %v", err)
	}
	if got, ok, err := s.Secret(settings.AccountSecretName("cloudflare", "work")); err != nil || !ok || got != "work-first" {
		t.Fatalf("work account after default renewals = %q, %v, %v, want untouched", got, ok, err)
	}
	// A token by hand takes its place.
	if err := s.SetSecret(name, "by-hand"); err != nil {
		t.Fatal(err)
	}
	if got, err := key(); got != "by-hand" || err != nil {
		t.Fatalf("%q, %v", got, err)
	}
	fail = nil
	if err := s.SetGrant("cloudflare", "work", cloudflare.Grant{Access: "work-first", Refresh: "w", Expires: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got, err := keyOn("work"); got != "second-w" || err != nil {
		t.Fatalf("work after renewal = %q, %v", got, err)
	}
	if got, ok, err := s.Secret(name); err != nil || !ok || got != "by-hand" {
		t.Fatalf("default account after work renewal = %q, %v, %v, want by-hand", got, ok, err)
	}
	for _, lock := range []string{".cloudflare-default-sign-in.lock", ".cloudflare-work-sign-in.lock"} {
		if _, err := os.Stat(filepath.Join(dir, lock)); err != nil {
			t.Fatalf("lock %s: %v", lock, err)
		}
	}
}

func TestCredentialResolvesTheDefaultAndNamedAccounts(t *testing.T) {
	svc := newService(t)
	store := svc.Store
	var source llm.AccountSource = store
	if err := store.SetSecret(settings.AccountSecretName("openai", "default"), "sk-default-abcd"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret(settings.AccountSecretName("openai", "work"), "sk-work-wxyz"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateAccount("openai", "work", "work@example.test", settings.AccountKindKey, "https://work.example.test/v1"); err != nil {
		t.Fatal(err)
	}
	cred, err := source.Credential(t.Context(), "openai", "")
	if err != nil || cred.Key != "sk-default-abcd" || cred.Account != "default" || cred.BaseURL != "" {
		t.Fatalf("default credential = %+v, %v, want sk-default-abcd on default", cred, err)
	}
	cred, err = source.Credential(t.Context(), "openai", "work")
	if err != nil || cred.Key != "sk-work-wxyz" || cred.Account != "work" || cred.BaseURL != "https://work.example.test/v1" {
		t.Fatalf("work credential = %+v, %v, want sk-work-wxyz with the account base URL", cred, err)
	}
	if err := store.SetDefaultAccount("openai", "work"); err != nil {
		t.Fatal(err)
	}
	cred, err = source.Credential(t.Context(), "openai", "")
	if err != nil || cred.Key != "sk-work-wxyz" || cred.Account != "work" {
		t.Fatalf("credential after default change = %+v, %v, want work", cred, err)
	}
	if _, err := source.Credential(t.Context(), "openai", "missing"); !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("missing account error = %v, want llm.ErrNoKey", err)
	}
}

func TestACloudflareSignInBoundToWorkKeepsTheDefaultBaseURL(t *testing.T) {
	s := newService(t)
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		t.Fatal(err)
	}
	beforeBase := cfg.Providers["cloudflare"].BaseURL
	s.Doer = cloudflareAPI{accounts: `[{"id":"acc1","name":"Me"},{"id":"acc2","name":"Work"}]`}
	done, err := way(t, s, "cloudflare-models").For("work").Complete(t.Context(), "good-token")
	if err != nil || len(done.Choices) != 2 {
		t.Fatalf("%+v, %v", done, err)
	}
	label, err := done.Choices[1].Pick(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(label, "next session") {
		t.Fatalf("work sign-in label = %q, must not promise a provider switch", label)
	}
	if cfg, err = s.Store.ModelConfig(); err != nil {
		t.Fatal(err)
	}
	if cfg.Providers["cloudflare"].BaseURL != beforeBase {
		t.Fatalf("default provider base URL = %q, want %q unchanged", cfg.Providers["cloudflare"].BaseURL, beforeBase)
	}
	account, ok, err := s.Store.Account("cloudflare", "work")
	if err != nil || !ok || account.Name != "Work" || account.Kind != settings.AccountKindKey || account.BaseURL != cloudflare.ModelsURL("acc2") {
		t.Fatalf("work account = %+v, %v, %v, want Work key with acc2 BaseURL", account, ok, err)
	}
	if got, ok, err := s.Store.Secret(settings.AccountSecretName("cloudflare", "work")); err != nil || !ok || got != "good-token" {
		t.Fatalf("work secret = %q, %v, %v, want good-token", got, ok, err)
	}
	if _, ok, err := s.Store.Secret(settings.ProviderSecretName("cloudflare")); err != nil || ok {
		t.Fatalf("default secret = %v, %v, want absent", ok, err)
	}
}
