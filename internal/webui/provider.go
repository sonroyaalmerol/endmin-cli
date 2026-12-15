package webui

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/a-h/templ"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"golang.org/x/oauth2"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const flowCookieName = "endmin_oidc_flow"

type OIDCStore interface {
	UpsertIdentity(Identity) (User, error)
	User(string) (User, error)
	Session(string) (User, AccountSessionData, error)
	CreateSession(AccountSessionData) (string, error)
	UpdateSession(string, AccountSessionData) error
	DeleteSession(string) error
	HasSessions(string) (bool, error)
	RevokeSessions(string) error
	RevokeBySID(string, string) ([]string, error)
	RevokeBySubject(string, string) ([]string, error)
}

type OIDCOptions struct {
	Config       OIDCConfig
	Store        OIDCStore
	Logger       *slog.Logger
	HTTPClient   *http.Client
	Now          func() time.Time
	OnSessionEnd func(userID string)
}

type OIDCProvider struct {
	cfg           OIDCConfig
	store         OIDCStore
	log           *slog.Logger
	provider      *oidc.Provider
	verifier      *oidc.IDTokenVerifier
	oauth         *oauth2.Config
	userInfoURL   string
	endSessionURL string
	key           []byte
	now           func() time.Time
	onSessionEnd  func(userID string)

	replayMu sync.Mutex
	replay   map[string]time.Time

	refreshMu sync.Mutex
	refreshes map[string]time.Time
}

type discovery struct {
	Issuer            string   `json:"issuer"`
	Authorization     string   `json:"authorization_endpoint"`
	Token             string   `json:"token_endpoint"`
	UserInfo          string   `json:"userinfo_endpoint"`
	EndSession        string   `json:"end_session_endpoint"`
	SigningAlgs       []string `json:"id_token_signing_alg_values_supported"`
	ScopesSupported   []string `json:"scopes_supported"`
	ResponseTypes     []string `json:"response_types_supported"`
	CodeChallengeAlgs []string `json:"code_challenge_methods_supported"`
}

func NewOIDC(ctx context.Context, opts OIDCOptions) (*OIDCProvider, error) {
	cfg, err := opts.Config.validate()
	if err != nil {
		return nil, err
	}
	if opts.Store == nil {
		return nil, ErrOIDCInvalidConfig
	}
	if ctx == nil {
		return nil, ErrNilContext
	}
	if opts.HTTPClient != nil {
		ctx = oidc.ClientContext(ctx, opts.HTTPClient)
	}
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidcauth: discover %s: %w", cfg.Issuer, err)
	}
	var disc discovery
	if err := provider.Claims(&disc); err != nil {
		return nil, fmt.Errorf("oidcauth: decode the discovery document: %w", err)
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	signingAlgs := supportedSigningAlgs(disc.SigningAlgs)
	verifier := provider.Verifier(&oidc.Config{
		ClientID:             cfg.ClientID,
		SupportedSigningAlgs: signingAlgs,
		Now:                  now,
	})
	key, err := cookieKey(cfg.CookieKeyPath)
	if err != nil {
		return nil, err
	}
	endpoint := provider.Endpoint()
	if cfg.ClientAuth == OIDCClientAuthPost {
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	} else {
		endpoint.AuthStyle = oauth2.AuthStyleInHeader
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &OIDCProvider{
		cfg:           cfg,
		store:         opts.Store,
		log:           log,
		provider:      provider,
		verifier:      verifier,
		userInfoURL:   disc.UserInfo,
		endSessionURL: disc.EndSession,
		key:           key,
		now:           now,
		onSessionEnd:  opts.OnSessionEnd,
		replay:        make(map[string]time.Time),
		refreshes:     make(map[string]time.Time),
		oauth: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     endpoint,
			RedirectURL:  cfg.RedirectURL,
			Scopes:       cfg.Scopes,
		},
	}, nil
}

func (p *OIDCProvider) Name() string {
	return p.cfg.ProviderName
}

func (p *OIDCProvider) SessionCookie() string {
	return p.cfg.SessionCookie
}

func (p *OIDCProvider) SignedOutPath() string {
	return p.cfg.SignedOutPath
}

func supportedSigningAlgs(algs []string) []string {
	known := map[string]bool{
		"RS256": true, "RS384": true, "RS512": true,
		"ES256": true, "ES384": true, "ES512": true,
		"PS256": true, "PS384": true, "PS512": true,
		"EdDSA": true,
	}
	out := make([]string, 0, len(algs))
	for _, alg := range algs {
		if !known[alg] {
			continue
		}
		out = append(out, alg)
	}
	return out
}

func cookieKey(path string) ([]byte, error) {
	if path == "" {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, fmt.Errorf("oidcauth: random cookie key: %w", err)
		}
		return key, nil
	}
	data, err := os.ReadFile(path)
	switch {
	case err == nil && len(data) >= 32:
		return data[:32], nil
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("oidcauth: read %s: %w", path, err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("oidcauth: random cookie key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("oidcauth: create %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, key, 0o600); err != nil {
		return nil, fmt.Errorf("oidcauth: write %s: %w", path, err)
	}
	return key, nil
}

type flowState struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Next     string `json:"next,omitempty"`
	Expires  int64  `json:"expires"`
}

func (p *OIDCProvider) signFlow(flow flowState) (string, error) {
	raw, err := json.Marshal(flow)
	if err != nil {
		return "", fmt.Errorf("oidcauth: encode the flow cookie: %w", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, p.key)
	if _, err := mac.Write([]byte(payload)); err != nil {
		return "", fmt.Errorf("oidcauth: sign the flow cookie: %w", err)
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (p *OIDCProvider) readFlow(value string) (flowState, error) {
	payload, signature, ok := cutLast(value, ".")
	if !ok {
		return flowState{}, ErrOIDCInvalidState
	}
	mac := hmac.New(sha256.New, p.key)
	if _, err := mac.Write([]byte(payload)); err != nil {
		return flowState{}, fmt.Errorf("oidcauth: sign the flow cookie: %w", err)
	}
	got, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return flowState{}, ErrOIDCInvalidState
	}
	if subtle.ConstantTimeCompare(got, mac.Sum(nil)) != 1 {
		return flowState{}, ErrOIDCInvalidState
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return flowState{}, ErrOIDCInvalidState
	}
	var flow flowState
	if err := json.Unmarshal(raw, &flow); err != nil {
		return flowState{}, ErrOIDCInvalidState
	}
	if flow.State == "" || flow.Nonce == "" || flow.Verifier == "" {
		return flowState{}, ErrOIDCInvalidState
	}
	if !p.now().Before(time.Unix(flow.Expires, 0)) {
		return flowState{}, ErrOIDCInvalidState
	}
	return flow, nil
}

func cutLast(value, sep string) (string, string, bool) {
	index := -1
	for i := len(value) - 1; i >= 0; i-- {
		if string(value[i]) == sep {
			index = i
			break
		}
	}
	if index <= 0 || index == len(value)-1 {
		return value, "", false
	}
	return value[:index], value[index+len(sep):], true
}

func (p *OIDCProvider) setFlowCookie(w http.ResponseWriter, flow flowState) error {
	value, err := p.signFlow(flow)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     flowCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   int(flowTTL / time.Second),
		HttpOnly: true,
		Secure:   p.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

func (p *OIDCProvider) clearFlowCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     flowCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   p.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func (p *OIDCProvider) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     p.cfg.SessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(p.cfg.SessionTTL / time.Second),
		HttpOnly: true,
		Secure:   p.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func (p *OIDCProvider) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     p.cfg.SessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   p.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func (p *OIDCProvider) sessionToken(r *http.Request) string {
	cookie, err := r.Cookie(p.cfg.SessionCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (p *OIDCProvider) endSession(userID string) {
	if p.onSessionEnd == nil || userID == "" {
		return
	}
	remaining, err := p.store.HasSessions(userID)
	if err != nil {
		p.log.Warn("oidcauth: check the remaining sessions", "error", err)
	}
	if remaining {
		return
	}
	p.onSessionEnd(userID)
}

func OIDCSafeNext(next string) string {
	if next == "" || next[0] != '/' || len(next) > 1 && next[1] == '/' || len(next) > 1 && next[1] == '\\' {
		return "/"
	}
	for _, r := range next {
		if r == '\r' || r == '\n' || r == 0 {
			return "/"
		}
	}
	return next
}

func randomValue() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("oidcauth: random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func claimString(claims map[string]any, key string) string {
	if key == "" {
		return ""
	}
	value, ok := claims[key]
	if !ok {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case []any:
		for _, item := range typed {
			if text, ok := item.(string); ok {
				return text
			}
		}
	}
	return ""
}

func claimValues(claims map[string]any, key string) []string {
	if key == "" {
		return nil
	}
	value, ok := claims[key]
	if !ok {
		return nil
	}
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}

func claimMatches(claims map[string]any, key string, wanted []string) bool {
	values := claimValues(claims, key)
	if len(wanted) == 0 {
		return len(values) > 0
	}
	for _, value := range values {
		if slices.Contains(wanted, value) {
			return true
		}
	}
	return false
}

type providerPreset struct {
	ID           string
	Label        string
	Name         string
	BaseURL      string
	KeyURL       string
	Builtin      bool
	Tools        bool
	JSONSchema   bool
	OperatorOnly bool
	Custom       bool
	Suggest      []string
}

var providerPresetTable = []providerPreset{
	{ID: "openai", Label: "OpenAI", Name: spec.ProviderOpenAI, Builtin: true, KeyURL: "https://platform.openai.com/api-keys", Suggest: []string{"gpt-5", "gpt-4.1", "gpt-4o"}},
	{ID: "anthropic", Label: "Anthropic", Name: "anthropic", BaseURL: "https://api.anthropic.com/v1/", KeyURL: "https://console.anthropic.com/settings/keys", Tools: true, Suggest: []string{"claude-sonnet-4-5", "claude-sonnet-4", "claude-3-7-sonnet"}},
	{ID: "gemini", Label: "Google Gemini", Name: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/", KeyURL: "https://aistudio.google.com/apikey", Tools: true, Suggest: []string{"gemini-2.5-pro", "gemini-2.5-flash"}},
	{ID: "openrouter", Label: "OpenRouter", Name: spec.ProviderOpenRouter, Builtin: true, KeyURL: "https://openrouter.ai/keys", Suggest: []string{"claude-sonnet-4.5", "gpt-5"}},
	{ID: "deepseek", Label: "DeepSeek", Name: spec.ProviderDeepSeek, Builtin: true, KeyURL: "https://platform.deepseek.com/api_keys", Suggest: []string{"deepseek-chat"}},
	{ID: "groq", Label: "Groq", Name: "groq", BaseURL: "https://api.groq.com/openai/v1", KeyURL: "https://console.groq.com/keys", Tools: true, Suggest: []string{"llama-3.3-70b", "llama-3.1-8b"}},
	{ID: "mistral", Label: "Mistral", Name: "mistral", BaseURL: "https://api.mistral.ai/v1", KeyURL: "https://console.mistral.ai/api-keys/", Tools: true, Suggest: []string{"mistral-large-latest", "mistral-small-latest"}},
	{ID: spec.ProviderZAI, Label: "Z.ai", Name: spec.ProviderZAI, Builtin: true, KeyURL: "https://z.ai/manage-apikey/apikey-list", Suggest: []string{"glm-5", "glm-4.6"}},
	{ID: spec.ProviderOllamaCloud, Label: "Ollama Cloud", Name: spec.ProviderOllamaCloud, Builtin: true, KeyURL: "https://ollama.com/settings/keys", Suggest: []string{"kimi-k2", "deepseek-v3"}},
	{ID: spec.ProviderOpenCodeGo, Label: "OpenCode Go", Name: spec.ProviderOpenCodeGo, Builtin: true, Suggest: []string{"glm-5"}},
	{ID: "ollama-local", Label: "Ollama (this machine)", Name: "ollama", BaseURL: "http://localhost:11434/v1", OperatorOnly: true, Suggest: []string{"llama3.3", "qwen3"}},
	{ID: "custom", Label: "Other (OpenAI-compatible)", Name: "", Custom: true},
}

func presetByID(id string) (providerPreset, bool) {
	for _, preset := range providerPresetTable {
		if preset.ID == id {
			return preset, true
		}
	}
	return providerPreset{}, false
}

func (s *Server) presetBaseURL(preset providerPreset) string {
	if preset.Custom {
		return ""
	}
	if s.opts.Settings != nil {
		if cfg, err := s.opts.Settings.ModelConfig(); err == nil {
			if provider, ok := spec.LookupProvider(cfg.Providers, preset.Name); ok {
				if baseURL := strings.TrimSpace(provider.BaseURL); baseURL != "" {
					return strings.TrimRight(baseURL, "/")
				}
			}
		}
	}
	if provider, ok := spec.LookupProvider(nil, preset.Name); ok {
		if baseURL := strings.TrimSpace(provider.BaseURL); baseURL != "" {
			return strings.TrimRight(baseURL, "/")
		}
	}
	return strings.TrimRight(strings.TrimSpace(preset.BaseURL), "/")
}

func (s *Server) visiblePresets(ctx context.Context) []providerPreset {
	out := make([]providerPreset, 0, len(providerPresetTable))
	for _, preset := range providerPresetTable {
		if preset.OperatorOnly && s.opts.Tenant != nil {
			if s.opts.Tenant.Egress == nil {
				continue
			}
			baseURL := s.presetBaseURL(preset)
			if baseURL == "" || s.opts.Tenant.Egress.CheckURL(ctx, baseURL, nil) != nil {
				continue
			}
		}
		out = append(out, preset)
	}
	return out
}

func checkProviderBaseURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return errors.New("Enter an http:// or https:// base URL.")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("The base URL must start with http:// or https://.")
	}
	if parsed.Host == "" {
		return errors.New("The base URL must include a host.")
	}
	return nil
}

func (s *Server) resolvePreset(form url.Values) (string, string, providerPreset, error) {
	preset, ok := presetByID(strings.TrimSpace(form.Get("preset")))
	if !ok {
		return "", "", providerPreset{}, errors.New("Choose a provider preset.")
	}
	if preset.Custom {
		name := strings.TrimSpace(form.Get("name"))
		if err := spec.CheckProviderName(name); err != nil {
			return "", "", preset, fmt.Errorf("Provider name: %w", err)
		}
		baseURL := strings.TrimSpace(form.Get("baseURL"))
		if err := checkProviderBaseURL(baseURL); err != nil {
			return "", "", preset, err
		}
		return name, strings.TrimRight(baseURL, "/"), preset, nil
	}
	baseURL := s.presetBaseURL(preset)
	if baseURL == "" {
		return "", "", preset, errors.New("This provider has no base URL; set one in the advanced editor.")
	}
	return preset.Name, baseURL, preset, nil
}

const (
	quickKeyMaxLength     = 4 * 1024
	quickModelMaxLength   = 200
	quickTestTimeout      = 10 * time.Second
	quickTestMaxBody      = 1 << 20
	quickModelLimit       = 500
	quickInvalidDocNotice = "Your model configuration has an error; repair it in Advanced model configuration."
)

func (s *Server) configQuickProvider(r *http.Request) views.ConfigQuickCard {
	return s.quickCard(r, "", nil, "")
}

func (s *Server) quickCard(r *http.Request, selectedID string, form url.Values, errText string) views.ConfigQuickCard {
	card := views.ConfigQuickCard{Writable: s.remoteConfigWritable(r), Error: errText}
	presets := s.visiblePresets(r.Context())
	if len(presets) == 0 {
		card.Error = "No provider presets are available on this server."
		return card
	}
	preset := presets[0]
	for _, candidate := range presets {
		if candidate.ID == selectedID {
			preset = candidate
		}
	}
	options := make([]ui.SelectOption, 0, len(presets))
	for _, candidate := range presets {
		options = append(options, ui.SelectOption{Value: candidate.ID, Label: candidate.Label, Selected: candidate.ID == preset.ID})
	}
	card.Presets = options
	fields := s.quickFields(preset)
	if fields.Custom && form != nil {
		fields.Name.Value = strings.TrimSpace(form.Get("name"))
		fields.BaseURL.Value = strings.TrimSpace(form.Get("baseURL"))
	}
	card.Fields = fields
	return card
}

func (s *Server) quickFields(preset providerPreset) views.ConfigQuickFieldSet {
	fields := views.ConfigQuickFieldSet{Preset: preset.ID, Label: preset.Label, Custom: preset.Custom}
	fields.Key = views.ConfigQuickField{
		ID:          "quick-provider-key",
		Name:        "key",
		Label:       "API key",
		Type:        "password",
		Placeholder: "Paste the provider key",
		Hint:        "Stored keys are never shown again.",
		Link:        preset.KeyURL,
		LinkText:    "Get a key",
	}
	if preset.ID == "ollama-local" {
		fields.Key.Hint = "Leave blank if this Ollama install does not need a key."
	}
	name := preset.Name
	if preset.Custom {
		name = ""
	}
	if s.opts.Settings != nil && name != "" {
		if set, hint := s.opts.Settings.SecretStatus(settings.ProviderSecretName(name)); set {
			fields.Key.Hint = "A key is already stored (" + hint + "). Leave blank to reuse it."
		}
	}
	if preset.Custom {
		fields.Name = views.ConfigQuickField{ID: "quick-provider-name", Name: "name", Label: "Provider name", Placeholder: "my-provider", Hint: "Letters, digits, dots, dashes and underscores."}
		fields.BaseURL = views.ConfigQuickField{ID: "quick-provider-base-url", Name: "baseURL", Label: "Base URL", Placeholder: "https://api.example.com/v1", Hint: "OpenAI-compatible base URL, including /v1 if the API needs it."}
	}
	return fields
}

func (s *Server) quickFieldsFor(ctx context.Context, form url.Values) views.ConfigQuickFieldSet {
	preset, ok := presetByID(strings.TrimSpace(form.Get("preset")))
	if !ok {
		presets := s.visiblePresets(ctx)
		if len(presets) == 0 {
			return views.ConfigQuickFieldSet{Error: "No provider presets are available on this server."}
		}
		preset = presets[0]
	}
	return s.quickFields(preset)
}

func (s *Server) handleProviderQuickFields(w http.ResponseWriter, r *http.Request) {
	if !s.configWriteGate(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.render(w, r, http.StatusOK, views.ConfigQuickFields(views.ConfigQuickFieldSet{Error: "Invalid form."}))
		return
	}
	s.render(w, r, http.StatusOK, views.ConfigQuickFields(s.quickFieldsFor(r.Context(), r.Form)))
}

func (s *Server) providerTestDoer() *http.Client {
	if s.opts.Tenant != nil && s.opts.Tenant.Egress != nil {
		return s.opts.Tenant.Egress.Client()
	}
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (s *Server) providerTestKey(name string, form url.Values) (string, error) {
	key := strings.TrimSpace(form.Get("key"))
	if key == "" {
		if s.opts.Settings != nil && name != "" {
			if stored, ok, err := s.opts.Settings.Secret(settings.ProviderSecretName(name)); err == nil && ok {
				return stored, nil
			}
		}
		return "", nil
	}
	if len(key) > quickKeyMaxLength {
		return "", errors.New("The key is too long.")
	}
	if strings.ContainsAny(key, "\r\n") {
		return "", errors.New("The key must be a single line.")
	}
	return key, nil
}

func (s *Server) handleProviderTest(w http.ResponseWriter, r *http.Request) {
	if !s.configWriteGate(w, r) {
		return
	}
	if !s.providerTestMu.TryLock() {
		s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: "A test is already running."}))
		return
	}
	defer s.providerTestMu.Unlock()
	if err := r.ParseForm(); err != nil {
		s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: "Invalid form."}))
		return
	}
	name, baseURL, preset, err := s.resolvePreset(r.Form)
	if err != nil {
		s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: err.Error()}))
		return
	}
	if s.opts.Tenant != nil && s.opts.Tenant.Egress != nil {
		if err := s.opts.Tenant.Egress.CheckURL(r.Context(), baseURL, nil); err != nil {
			message := "the base URL points to a private or internal address; ask the operator to allow it"
			if guardErr := s.tenantProviderEgress(r.Context(), map[string]spec.Provider{name: {BaseURL: baseURL}}); guardErr != nil {
				message = guardErr.Error()
			}
			s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: message}))
			return
		}
	}
	key, err := s.providerTestKey(name, r.Form)
	if err != nil {
		s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: err.Error()}))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), quickTestTimeout)
	defer cancel()
	s.render(w, r, http.StatusOK, views.ConfigQuickResult(s.providerTest(ctx, preset, baseURL, key)))
}

func (s *Server) providerTest(ctx context.Context, preset providerPreset, baseURL, key string) views.ConfigQuickOutcome {
	doer := s.providerTestDoer()
	status, body, err := providerRequest(ctx, doer, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", key, nil)
	if err != nil {
		return views.ConfigQuickOutcome{Message: providerTestError(err)}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return views.ConfigQuickOutcome{Message: "Key rejected"}
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		if len(preset.Suggest) == 0 {
			return views.ConfigQuickOutcome{Message: fmt.Sprintf("HTTP %d", status)}
		}
		return s.providerChatProbe(ctx, doer, preset, baseURL, key)
	case status < 200 || status > 299:
		return views.ConfigQuickOutcome{Message: fmt.Sprintf("HTTP %d", status)}
	}
	models := modelIDs(body)
	return views.ConfigQuickOutcome{OK: true, Message: quickConnectedMessage(len(models)), Models: quickModelOptions(models, preset.Suggest), Default: true}
}

func (s *Server) providerChatProbe(ctx context.Context, doer *http.Client, preset providerPreset, baseURL, key string) views.ConfigQuickOutcome {
	payload, err := json.Marshal(map[string]any{
		"model":      preset.Suggest[0],
		"max_tokens": 1,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
	})
	if err != nil {
		return views.ConfigQuickOutcome{Message: "Could not build the test request."}
	}
	status, _, err := providerRequest(ctx, doer, http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", key, payload)
	if err != nil {
		return views.ConfigQuickOutcome{Message: providerTestError(err)}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return views.ConfigQuickOutcome{Message: "Key rejected"}
	case status < 200 || status > 299:
		return views.ConfigQuickOutcome{Message: fmt.Sprintf("HTTP %d", status)}
	}
	model := preset.Suggest[0]
	return views.ConfigQuickOutcome{OK: true, Message: "Connected · chat check passed", Models: []ui.SelectOption{{Value: model, Label: model, Selected: true}}, Default: true}
}

func providerRequest(ctx context.Context, doer *http.Client, method, target, key string, body []byte) (status int, data []byte, err error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := doer.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer base.JoinErr(&err, resp.Body.Close)
	data, err = io.ReadAll(io.LimitReader(resp.Body, quickTestMaxBody))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

func providerTestError(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "The test timed out."
	case errors.Is(err, base.ErrBlocked):
		return "The provider address is blocked by the egress guard; ask the operator to allow it."
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "The test timed out."
	}
	return "Could not reach the provider."
}

func quickConnectedMessage(count int) string {
	return fmt.Sprintf("Connected · %d models", count)
}

func modelIDs(body []byte) []string {
	return llm.ParseModelIDs(body, quickModelLimit)
}

func quickModelOptions(models, suggest []string) []ui.SelectOption {
	selected := quickSuggestedModel(models, suggest)
	out := make([]ui.SelectOption, 0, len(models))
	for _, id := range models {
		out = append(out, ui.SelectOption{Value: id, Label: id, Selected: id == selected})
	}
	return out
}

func quickSuggestedModel(models, suggest []string) string {
	for _, hint := range suggest {
		hint = strings.ToLower(hint)
		for _, id := range models {
			if strings.Contains(strings.ToLower(id), hint) {
				return id
			}
		}
	}
	if len(models) > 0 {
		return models[0]
	}
	return ""
}

func (s *Server) handleProviderQuickSave(w http.ResponseWriter, r *http.Request) {
	if !s.configWriteGate(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	presetID := strings.TrimSpace(r.PostForm.Get("preset"))
	name, baseURL, preset, err := s.resolvePreset(r.PostForm)
	if err != nil {
		s.renderQuickError(w, r, presetID, r.PostForm, err.Error())
		return
	}
	key, err := s.quickSaveKey(name, preset, r.PostForm)
	if err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
		return
	}
	model := strings.TrimSpace(r.PostForm.Get("model"))
	makeDefault := quickDefaultChecked(r.PostForm)
	if makeDefault && model != "" {
		if err := checkQuickModel(model); err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
			return
		}
	}
	doc, err := s.opts.Settings.ModelConfigDoc()
	if err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
		return
	}
	cfg := spec.ModelConfig{}
	if !blankModelDoc(doc) {
		parsed, err := spec.ParseModelConfig(doc, nil)
		if err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, quickInvalidDocNotice)
			return
		}
		cfg = parsed
	}
	top, err := decodeModelDoc(doc)
	if err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, quickInvalidDocNotice)
		return
	}
	if !preset.Builtin {
		if err := applyQuickProvider(top, name, baseURL, preset); err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
			return
		}
	}
	if makeDefault && model != "" {
		if err := applyQuickPrimary(top, cfg.Chain(spec.Primary), name+"/"+model); err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
			return
		}
	}
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
		return
	}
	if s.opts.Tenant != nil {
		sanitized, err := s.tenantModelDoc(r.Context(), out)
		if err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
			return
		}
		out = sanitized
	}
	if err := s.opts.Settings.SetModelConfig(out); err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
		return
	}
	if key != "" {
		if err := s.opts.Settings.SetSecret(settings.ProviderSecretName(name), key); err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
			return
		}
	}
	s.modelsMu.Lock()
	s.modelsLoaded = false
	s.modelsMu.Unlock()
	s.invalidateProviderModels()
	message := "Added " + preset.Label + "."
	if makeDefault && model != "" {
		message = "Added " + preset.Label + ". " + model + " is first in the primary assignment."
	}
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	}
	card := s.quickCard(r, preset.ID, nil, "")
	card.Result = views.ConfigQuickOutcome{OK: true, Message: message}
	s.renderAt(w, r, http.StatusOK, views.ConfigQuickProvider(card), s.quickSavedSections(r))
}

func (s *Server) quickSavedSections(r *http.Request) templ.Component {
	form := s.configModelForm(r)
	form.Saved = true
	return views.ConfigQuickSavedSections(form, s.configSecrets(r))
}

func (s *Server) renderQuickError(w http.ResponseWriter, r *http.Request, presetID string, form url.Values, errText string) {
	s.renderAt(w, r, http.StatusOK, views.ConfigQuickProvider(s.quickCard(r, presetID, form, errText)))
}

func (s *Server) quickSaveKey(name string, preset providerPreset, form url.Values) (string, error) {
	key := strings.TrimSpace(form.Get("key"))
	if key != "" {
		if len(key) > quickKeyMaxLength {
			return "", errors.New("The key is too long.")
		}
		if strings.ContainsAny(key, "\r\n") {
			return "", errors.New("The key must be a single line.")
		}
		return key, nil
	}
	if preset.ID == "ollama-local" {
		return "", nil
	}
	if name != "" && s.opts.Settings != nil {
		if _, ok, err := s.opts.Settings.Secret(settings.ProviderSecretName(name)); err == nil && ok {
			return "", nil
		}
	}
	return "", errors.New("Paste the provider key first.")
}

func quickDefaultChecked(form url.Values) bool {
	switch strings.TrimSpace(form.Get("default")) {
	case "", "false", "0", "off":
		return false
	}
	return true
}

func checkQuickModel(model string) error {
	switch {
	case len(model) > quickModelMaxLength:
		return errors.New("The model id is too long.")
	case strings.IndexFunc(model, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0:
		return errors.New("The model id must not contain whitespace.")
	}
	return nil
}

func applyQuickProvider(doc map[string]json.RawMessage, name, baseURL string, preset providerPreset) error {
	providers := map[string]map[string]any{}
	if raw, ok := doc["providers"]; ok {
		if err := json.Unmarshal(raw, &providers); err != nil {
			return errors.New("The stored providers are not a JSON object; repair them in Advanced model configuration.")
		}
	}
	if providers == nil {
		providers = map[string]map[string]any{}
	}
	entry := providers[name]
	if entry == nil {
		entry = map[string]any{}
	}
	entry["baseURL"] = baseURL
	if preset.Custom {
		keepQuickFlag(entry, "tools", preset.Tools)
		keepQuickFlag(entry, "jsonSchema", preset.JSONSchema)
	} else {
		entry["tools"] = preset.Tools
		entry["jsonSchema"] = preset.JSONSchema
	}
	providers[name] = entry
	return setModelValue(doc, "providers", providers)
}

func keepQuickFlag(entry map[string]any, key string, value bool) {
	if _, ok := entry[key]; !ok {
		entry[key] = value
	}
}

func applyQuickPrimary(doc map[string]json.RawMessage, existing []string, key string) error {
	chain := make([]string, 0, len(existing)+1)
	chain = append(chain, key)
	for _, entry := range existing {
		if entry == key {
			continue
		}
		chain = append(chain, entry)
	}
	roles := map[string][]string{}
	if raw, ok := doc["roles"]; ok {
		if err := json.Unmarshal(raw, &roles); err != nil {
			return err
		}
	}
	roles["primary"] = chain
	delete(doc, "preferences")
	return setModelValue(doc, "roles", roles)
}
