package steps

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/github"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/setup"
)

type place struct {
	enabled, up atomic.Bool
}

func (p *place) Enable() error { p.enabled.Store(true); return nil }
func (p *place) Status() (bool, string, string) {
	if p.up.Load() {
		return true, "box.tail.ts.net", ""
	}
	if p.enabled.Load() {
		return false, "", "https://login.tailscale.com/a/1"
	}
	return false, "", ""
}

type home struct {
	engine *setup.Engine
	store  *settings.Store
	cfg    *settings.ConfigService
	api    string
	gh     *github.GitHub
	net    *place
}

// newHome is a machine nothing is set up on, with no way to the internet.
func newHome(t *testing.T, program string) *home {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "gitconfig"))
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN", "OPENAI_API_KEY", "OPENROUTER_API_KEY", "ZAI_API_KEY", "DEEPSEEK_API_KEY", "OLLAMA_CLOUD_API_KEY", "OPENCODE_GO_API_KEY", "CLOUDFLARE_API_TOKEN"} {
		t.Setenv(name, "")
	}
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if key != "good-key" && key != "good-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"small"},{"id":"large"}]}`))
		case "/user":
			_, _ = w.Write([]byte(`{"login":"ada","name":"Ada L","id":7}`))
		}
	}))
	t.Cleanup(api.Close)
	doc, err := json.Marshal(map[string]any{"providers": map[string]any{"openai": map[string]any{"baseURL": api.URL + "/v1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelConfig(doc); err != nil {
		t.Fatal(err)
	}
	cfg := settings.NewConfigService(store, dir, dir, nil)
	h := &home{store: store, cfg: cfg, api: api.URL, gh: &github.GitHub{Store: store, Program: program, API: api.URL}, net: &place{}}
	h.engine = setup.New(t.Context(), dir, All(Deps{Config: cfg, GitHub: h.gh, Tailnet: h.net}), nil, nil)
	t.Cleanup(func() { _ = h.engine.Close() })
	return h
}

func (h *home) step(id string) setup.Step {
	for _, s := range h.engine.Status().Steps {
		if s.ID == id {
			return s
		}
	}
	return setup.Step{}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 1000 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// answer waits for a question with prompt and problem, and answers it.
func (h *home) answer(t *testing.T, id, prompt, problem, value string) setup.Question {
	t.Helper()
	var q setup.Question
	waitFor(t, id+": "+prompt+" "+problem, func() bool {
		s := h.step(id)
		if s.Question == nil || !strings.Contains(s.Question.Prompt, prompt) || !strings.Contains(s.Question.Error, problem) || problem == "" && s.Question.Error != "" {
			return false
		}
		q = *s.Question
		return true
	})
	if value != "" {
		if err := h.engine.Answer(id, q.ID, value); err != nil {
			t.Fatal(err)
		}
	}
	return q
}

func TestModelsAreSetUpInOneGo(t *testing.T) {
	h := newHome(t, "no-such-gh")
	if err := h.engine.Start(Models); err != nil {
		t.Fatal(err)
	}
	q := h.answer(t, Models, "How should endmin reach an AI model", "", "key:openai")
	if !slices.ContainsFunc(q.Options, func(o setup.Option) bool { return o.ID == "key:openrouter" }) {
		t.Errorf("options = %+v", q.Options)
	}
	if q := h.answer(t, Models, "API key", "", "bad-key"); q.Kind != setup.Secret || q.URL == "" {
		t.Errorf("question = %+v, want a secret, and where to get it", q)
	}
	if _, ok, _ := h.store.Secret(settings.ProviderSecretName("openai")); ok && h.step(Models).State == setup.Done {
		t.Error("a bad key counts as set up")
	}
	h.answer(t, Models, "API key", "does not accept", "good-key")
	h.answer(t, Models, "Which model should you talk to", "", "openai/large")
	h.answer(t, Models, "Which model should lead the workflows", "", "openai/large")
	waitFor(t, "models", func() bool { return h.step(Models).State == setup.Done })
	h.engine.Check(t.Context())
	if lead := h.step(Lead); lead.State != setup.Done || lead.Detail != "openai/large" {
		t.Fatalf("main model = %+v", lead)
	}
	if !h.engine.Status().Ready {
		t.Fatal("not ready though there is a model")
	}
}

func TestClaudeSignInWaysAreOfferedAndHideTheirKeyRow(t *testing.T) {
	h := newHome(t, "no-such-gh")
	if err := h.engine.Start(Models); err != nil {
		t.Fatal(err)
	}
	q := h.answer(t, Models, "How should endmin reach an AI model", "", "")
	byID := map[string]setup.Option{}
	for _, o := range q.Options {
		byID[o.ID] = o
	}
	for _, id := range []string{"sign-in:claude-oauth", "sign-in:claude-oauth-token"} {
		opt, ok := byID[id]
		if !ok {
			t.Fatalf("option %q missing from %+v", id, q.Options)
		}
		if !strings.Contains(opt.Doc, "Claude subscription") {
			t.Errorf("%s doc = %q, want it to explain the Claude subscription", id, opt.Doc)
		}
	}
	if _, ok := byID["key:anthropic"]; !ok {
		t.Errorf("the anthropic API-key option is missing: %+v", q.Options)
	}
	if _, ok := byID["key:openrouter"]; !ok {
		t.Errorf("the openrouter API-key option is missing: %+v", q.Options)
	}
	if opt, ok := byID["key:claude-oauth"]; ok {
		t.Errorf("key row for claude-oauth should be hidden, got %+v", opt)
	}
}

func TestGitHubIsSignedInWithACode(t *testing.T) {
	h := newHome(t, "no-such-gh")
	var approved atomic.Bool
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := `{"error":"authorization_pending"}`
		switch {
		case r.FormValue("client_id") != "app-1":
			answer = `{"error":"unauthorized_client","error_description":"no such app"}`
		case r.URL.Path == "/login/device/code":
			answer = `{"device_code":"d1","user_code":"AB12-CD34","verification_uri":"https://github.com/login/device","expires_in":900,"interval":0}`
		case r.FormValue("device_code") == "d1" && approved.Load():
			answer = `{"access_token":"good-token","token_type":"bearer"}`
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(site.Close)
	h.gh.Site = site.URL
	if err := h.store.Set("github.client_id", "app-1"); err != nil {
		t.Fatal(err)
	}
	if err := h.engine.Start(GitHub); err != nil {
		t.Fatal(err)
	}
	h.answer(t, GitHub, "How do you want to sign in", "", "browser")
	q := h.answer(t, GitHub, "Sign in to GitHub", "", "")
	if q.Code != "AB12-CD34" || q.URL != "https://github.com/login/device" || q.Kind != setup.Link {
		t.Fatalf("question = %+v", q)
	}
	approved.Store(true)
	waitFor(t, "the sign-in", func() bool { return h.step(GitHub).State == setup.Done })
	if got := h.step(GitHub).Detail; got != "signed in as ada" {
		t.Fatalf("detail = %q", got)
	}
	if _, err := exec.LookPath("git"); err != nil {
		return
	}
	if err := h.engine.Start(Identity); err != nil {
		t.Fatal(err)
	}
	if q := h.answer(t, Identity, "Your name", "", "Ada L"); q.Default != "Ada L" {
		t.Errorf("name proposed = %q", q.Default)
	}
	if q := h.answer(t, Identity, "email", "", "nonsense"); q.Default != "7+ada@users.noreply.github.com" {
		t.Errorf("address proposed = %q", q.Default)
	}
	h.answer(t, Identity, "email", "not an email", "ada@example.com")
	waitFor(t, "the identity", func() bool { return h.step(Identity).Detail == "Ada L <ada@example.com>" })
}

func TestGitAsksTheUserAndGoesOn(t *testing.T) {
	h := newHome(t, "no-such-gh")
	c := &Credentials{Engine: h.engine, GitHub: h.gh, Store: h.store}
	type got struct {
		user, password string
		err            error
	}
	ask := func(host, repository string) chan got {
		out := make(chan got, 1)
		go func() {
			user, password, err := c.Get(context.Background(), host, repository)
			out <- got{user, password, err}
		}()
		return out
	}
	first := ask("github.com", "acme/private.git")
	h.answer(t, GitHub, "Make a token", "", "bad")
	if why := h.step(GitHub).Wanted; why != "git needs to sign in to GitHub for acme/private" {
		t.Errorf("wanted = %q", why)
	}
	h.answer(t, GitHub, "Make a token", "does not accept", "good-token")
	if g := <-first; g.err != nil || g.password != "good-token" || g.user == "" {
		t.Fatalf("git got %+v", g)
	}
	if g := <-ask("github.com", "acme/private"); g.err != nil || g.password != "good-token" {
		t.Fatalf("the next time git got %+v", g)
	}

	other := ask("git.acme.test", "x/y")
	h.answer(t, "git:git.acme.test", "user name", "", "ada")
	h.answer(t, "git:git.acme.test", "access token", "", "t0ken")
	if g := <-other; g.err != nil || g.user != "ada" || g.password != "t0ken" {
		t.Fatalf("git got %+v", g)
	}
	// The server turned it down: the user is asked anew, and may say no.
	if err := c.Refused(t.Context(), "git.acme.test", "t0ken"); err != nil {
		t.Fatal(err)
	}
	other = ask("git.acme.test", "x/y")
	h.answer(t, "git:git.acme.test", "user name", "", "")
	if err := h.engine.Leave("git:git.acme.test", true); err != nil {
		t.Fatal(err)
	}
	if g := <-other; !errors.Is(g.err, setup.ErrSkipped) {
		t.Fatalf("git got %+v, want that the user said no", g)
	}
	if g := <-ask("evil\nhost=x", ""); g.err == nil {
		t.Fatal("a host that is none was asked about")
	}
}

func TestTheTailnetIsJoinedWithOneLink(t *testing.T) {
	h := newHome(t, "no-such-gh")
	if err := h.engine.Start(Tailscale); err != nil {
		t.Fatal(err)
	}
	if q := h.answer(t, Tailscale, "Let endmin into your tailnet", "", ""); q.URL != "https://login.tailscale.com/a/1" || q.Paste != "" {
		t.Fatalf("question = %+v", q)
	}
	h.net.up.Store(true)
	waitFor(t, "the tailnet", func() bool { return h.step(Tailscale).Detail == "at box.tail.ts.net" })
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestASecondAccountCanBeAddedDuringSetup(t *testing.T) {
	h := newHome(t, "no-such-gh")
	doc, err := json.Marshal(spec.ModelConfig{Providers: map[string]spec.Provider{
		spec.ProviderOpenAI:     {BaseURL: h.api + "/v1"},
		spec.ProviderOpenRouter: {BaseURL: h.api + "/v1"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetModelConfig(doc); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetSecret(settings.AccountSecretName(spec.ProviderOpenRouter, settings.DefaultAccount), "good-key"); err != nil {
		t.Fatal(err)
	}
	h.cfg.Doer = doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "openrouter.ai" {
			return http.DefaultClient.Do(r)
		}
		if err := r.Body.Close(); err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"key":"second-key"}`)),
		}, nil
	})
	if err := h.engine.Start(Models); err != nil {
		t.Fatal(err)
	}
	q := h.answer(t, Models, "How should endmin reach an AI model", "", "")
	var add setup.Option
	for _, option := range q.Options {
		if option.ID == signInAddPrefix+spec.ProviderOpenRouter {
			add = option
		}
	}
	if add.Label != "Add another account" || !strings.Contains(add.Note, "OpenRouter") || add.Doc == "" {
		t.Fatalf("option %q = %+v, want an option to add a second OpenRouter account", signInAddPrefix+spec.ProviderOpenRouter, add)
	}
	h.answer(t, Models, "How should endmin reach an AI model", "", signInAddPrefix+spec.ProviderOpenRouter)
	h.answer(t, Models, "Account name", "", "   ")
	h.answer(t, Models, "Account name", "letter or digit", settings.DefaultAccount)
	h.answer(t, Models, "Account name", "already", "work")
	h.answer(t, Models, "Sign in: OpenRouter", "", "https://openrouter.ai/callback?code=the-code")
	h.answer(t, Models, "Which model should you talk to", "", spec.ProviderOpenRouter+"/large")
	h.answer(t, Models, "Which model should lead the workflows", "", sameModel)
	waitFor(t, "models", func() bool { return h.step(Models).State == setup.Done })
	accounts, err := h.cfg.Accounts(spec.ProviderOpenRouter)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 || accounts[0].Slug != settings.DefaultAccount || !accounts[0].Default || accounts[1].Slug != "work" || accounts[1].Default {
		t.Fatalf("accounts = %+v, want the default first and work second", accounts)
	}
	if key, ok, err := h.store.Secret(settings.AccountSecretName(spec.ProviderOpenRouter, settings.DefaultAccount)); err != nil || !ok || key != "good-key" {
		t.Errorf("default key = %q, %v, %v, want the first account's key kept", key, ok, err)
	}
	if key, ok, err := h.store.Secret(settings.AccountSecretName(spec.ProviderOpenRouter, "work")); err != nil || !ok || key != "second-key" {
		t.Errorf("work key = %q, %v, %v, want the key the sign-in made", key, ok, err)
	}
}

func TestAClaudeAccountIsAddedUnderClaudeOAuthDuringSetup(t *testing.T) {
	h := newHome(t, "no-such-gh")
	if err := h.store.SetSecret(settings.AccountSecretName(spec.ProviderClaudeOAuth, settings.DefaultAccount), "first-token"); err != nil {
		t.Fatal(err)
	}
	h.cfg.Doer = doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			if err := r.Body.Close(); err != nil {
				return nil, err
			}
		}
		switch r.URL.Host {
		case "console.anthropic.com":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"access_token":"second-access","refresh_token":"second-refresh","expires_in":3600}`)),
			}, nil
		case "api.anthropic.com":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"claude-live"}]}`)),
			}, nil
		default:
			return http.DefaultClient.Do(r)
		}
	})
	if err := h.engine.Start(Models); err != nil {
		t.Fatal(err)
	}
	q := h.answer(t, Models, "How should endmin reach an AI model", "", "")
	addID := signInAddPrefix + spec.ProviderClaudeOAuth
	var add setup.Option
	var addCount int
	for _, option := range q.Options {
		if strings.HasPrefix(option.ID, signInAddPrefix) {
			addCount++
			add = option
		}
	}
	if addCount != 1 || add.ID != addID {
		t.Fatalf("add options = %d, %+v, want only %q", addCount, add, addID)
	}
	if add.Label != "Add another account" || !strings.Contains(add.Note, "Claude OAuth") || add.Doc == "" {
		t.Fatalf("option %q = %+v, want an option to add a second Claude OAuth account", addID, add)
	}
	h.answer(t, Models, "How should endmin reach an AI model", "", addID)
	h.answer(t, Models, "Account name", "", settings.DefaultAccount)
	h.answer(t, Models, "Account name", "already", "work")
	h.answer(t, Models, "Sign in: Claude subscription", "", "the-code")
	h.answer(t, Models, "Which model should you talk to", "", spec.ProviderClaudeOAuth+"/claude-live")
	h.answer(t, Models, "Which model should lead the workflows", "", sameModel)
	waitFor(t, "models", func() bool { return h.step(Models).State == setup.Done })
	accounts, err := h.cfg.Accounts(spec.ProviderClaudeOAuth)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 || accounts[0].Slug != settings.DefaultAccount || !accounts[0].Default || accounts[1].Slug != "work" || accounts[1].Default {
		t.Fatalf("accounts = %+v, want the default first and work second", accounts)
	}
	if token, ok, err := h.store.Secret(settings.AccountSecretName(spec.ProviderClaudeOAuth, "work")); err != nil || !ok || token != "second-access" {
		t.Errorf("work account = %q, %v, %v, want the token from the second sign-in", token, ok, err)
	}
	if accounts, err := h.cfg.Accounts("claude"); err != nil || len(accounts) != 0 {
		t.Errorf("accounts under claude = %+v, %v, want none there", accounts, err)
	}
}

func TestAProviderWithNoAccountOffersNoAddOption(t *testing.T) {
	h := newHome(t, "no-such-gh")
	if err := h.engine.Start(Models); err != nil {
		t.Fatal(err)
	}
	q := h.answer(t, Models, "How should endmin reach an AI model", "", "")
	var signedIn bool
	for _, option := range q.Options {
		if strings.HasPrefix(option.ID, signInAddPrefix) {
			t.Errorf("option %+v offered although its provider has no account", option)
		}
		if option.ID == signInPrefix+spec.ProviderOpenRouter {
			signedIn = true
		}
	}
	if !signedIn {
		t.Fatalf("options = %+v, want the OpenRouter sign-in among them", q.Options)
	}
}

func TestCommandCodeIsOfferedAsAnAPIKey(t *testing.T) {
	h := newHome(t, "no-such-gh")
	if err := h.engine.Start(Models); err != nil {
		t.Fatal(err)
	}
	q := h.answer(t, Models, "How should endmin reach an AI model", "", "")
	index := slices.IndexFunc(q.Options, func(o setup.Option) bool { return o.ID == keyPrefix+spec.ProviderCommandCode })
	if index < 0 {
		t.Fatalf("options = %+v, want the Command Code API key among them", q.Options)
	}
	if label := q.Options[index].Label; label != "Command Code" {
		t.Fatalf("label = %q, want Command Code", label)
	}
}

func TestAProviderWithSeveralAccountsOffersNoAddOption(t *testing.T) {
	h := newHome(t, "no-such-gh")
	if err := h.store.SetSecret(settings.AccountSecretName(spec.ProviderOpenRouter, settings.DefaultAccount), "first-key"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetSecret(settings.AccountSecretName(spec.ProviderOpenRouter, "work"), "second-key"); err != nil {
		t.Fatal(err)
	}
	if err := h.engine.Start(Models); err != nil {
		t.Fatal(err)
	}
	q := h.answer(t, Models, "How should endmin reach an AI model", "", "")
	for _, option := range q.Options {
		if strings.HasPrefix(option.ID, signInAddPrefix) {
			t.Errorf("option %+v offered although its provider already has several accounts", option)
		}
	}
}

func TestASignInThatEndedIsRenewedWhereItIsNeeded(t *testing.T) {
	h := newHome(t, "no-such-gh")
	if err := h.store.SetSecret(settings.SecretGitHub, "old-token"); err != nil {
		t.Fatal(err)
	}
	c := &Credentials{Engine: h.engine, GitHub: h.gh, Store: h.store}
	done := make(chan error, 1)
	go func() {
		answer, err := c.Call(context.Background(), "a pull request is to be opened", http.MethodGet, "/user", nil)
		if err == nil && !strings.Contains(string(answer.Body), "ada") {
			err = errors.New(string(answer.Body))
		}
		done <- err
	}()
	h.answer(t, GitHub, "Make a token", "", "good-token")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
