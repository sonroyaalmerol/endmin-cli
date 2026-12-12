package oidcauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/sonroyaalmerol/endmin-cli/internal/accounts"
	"golang.org/x/oauth2"
)

const flowCookieName = "endmin_oidc_flow"

type Store interface {
	UpsertIdentity(accounts.Identity) (accounts.User, error)
	User(string) (accounts.User, error)
	Session(string) (accounts.User, accounts.SessionData, error)
	CreateSession(accounts.SessionData) (string, error)
	UpdateSession(string, accounts.SessionData) error
	DeleteSession(string) error
	HasSessions(string) (bool, error)
	RevokeSessions(string) error
	RevokeBySID(string, string) ([]string, error)
	RevokeBySubject(string, string) ([]string, error)
}

type Options struct {
	Config       Config
	Store        Store
	Logger       *slog.Logger
	HTTPClient   *http.Client
	Now          func() time.Time
	OnSessionEnd func(userID string)
}

type Provider struct {
	cfg           Config
	store         Store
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

func New(ctx context.Context, opts Options) (*Provider, error) {
	cfg, err := opts.Config.validate()
	if err != nil {
		return nil, err
	}
	if opts.Store == nil {
		return nil, ErrInvalidConfig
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
	if cfg.ClientAuth == ClientAuthPost {
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	} else {
		endpoint.AuthStyle = oauth2.AuthStyleInHeader
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Provider{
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

func (p *Provider) Name() string {
	return p.cfg.ProviderName
}

func (p *Provider) SessionCookie() string {
	return p.cfg.SessionCookie
}

func (p *Provider) SignedOutPath() string {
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

func (p *Provider) signFlow(flow flowState) (string, error) {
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

func (p *Provider) readFlow(value string) (flowState, error) {
	payload, signature, ok := cutLast(value, ".")
	if !ok {
		return flowState{}, ErrInvalidState
	}
	mac := hmac.New(sha256.New, p.key)
	if _, err := mac.Write([]byte(payload)); err != nil {
		return flowState{}, fmt.Errorf("oidcauth: sign the flow cookie: %w", err)
	}
	got, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return flowState{}, ErrInvalidState
	}
	if subtle.ConstantTimeCompare(got, mac.Sum(nil)) != 1 {
		return flowState{}, ErrInvalidState
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return flowState{}, ErrInvalidState
	}
	var flow flowState
	if err := json.Unmarshal(raw, &flow); err != nil {
		return flowState{}, ErrInvalidState
	}
	if flow.State == "" || flow.Nonce == "" || flow.Verifier == "" {
		return flowState{}, ErrInvalidState
	}
	if !p.now().Before(time.Unix(flow.Expires, 0)) {
		return flowState{}, ErrInvalidState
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

func (p *Provider) setFlowCookie(w http.ResponseWriter, flow flowState) error {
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

func (p *Provider) clearFlowCookie(w http.ResponseWriter) {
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

func (p *Provider) setSessionCookie(w http.ResponseWriter, token string) {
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

func (p *Provider) clearSessionCookie(w http.ResponseWriter) {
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

func (p *Provider) sessionToken(r *http.Request) string {
	cookie, err := r.Cookie(p.cfg.SessionCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (p *Provider) endSession(userID string) {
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

func SafeNext(next string) string {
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
		for _, want := range wanted {
			if value == want {
				return true
			}
		}
	}
	return false
}
