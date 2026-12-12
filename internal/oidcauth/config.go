package oidcauth

import (
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	ClientAuthBasic = "client_secret_basic"
	ClientAuthPost  = "client_secret_post"

	DefaultSessionCookie = "endmin_session"
	DefaultSessionTTL    = 168 * time.Hour
	DefaultUsernameClaim = "preferred_username"
	DefaultSignedOutPath = "/signed-out"
	flowTTL              = 10 * time.Minute
	refreshCooldown      = 30 * time.Second
	backchannelFreshness = 5 * time.Minute
	replayTTL            = 10 * time.Minute
)

var (
	ErrInvalidConfig   = errors.New("oidcauth: the configuration is invalid")
	ErrInvalidState    = errors.New("oidcauth: the state does not match")
	ErrInvalidNonce    = errors.New("oidcauth: the nonce does not match")
	ErrDenied          = errors.New("oidcauth: the identity provider denied the login")
	ErrDisallowed      = errors.New("oidcauth: the account is not allowed")
	ErrDisabled        = errors.New("oidcauth: the account is disabled")
	ErrNoIDToken       = errors.New("oidcauth: the token response has no id_token")
	ErrSubjectMismatch = errors.New("oidcauth: the userinfo subject does not match the id token")
	ErrStaleLogin      = errors.New("oidcauth: the authentication is too old")
	ErrNilContext      = errors.New("oidcauth: the context is nil")
)

type Config struct {
	Issuer                string
	ClientID              string
	ClientSecret          string
	RedirectURL           string
	Scopes                []string
	ClientAuth            string
	UsernameClaim         string
	AdminClaim            string
	AdminValues           []string
	AllowedClaim          string
	AllowedValues         []string
	Prompt                string
	MaxAge                time.Duration
	ACRValues             []string
	PostLogoutRedirectURL string
	ProviderName          string
	SessionCookie         string
	SessionTTL            time.Duration
	SecureCookies         bool
	SignedOutPath         string
	CookieKeyPath         string
}

func (c Config) validate() (Config, error) {
	c.Issuer = strings.TrimRight(strings.TrimSpace(c.Issuer), "/")
	c.ClientID = strings.TrimSpace(c.ClientID)
	c.RedirectURL = strings.TrimSpace(c.RedirectURL)
	c.ClientAuth = strings.ToLower(strings.TrimSpace(c.ClientAuth))
	c.UsernameClaim = strings.TrimSpace(c.UsernameClaim)
	c.AdminClaim = strings.TrimSpace(c.AdminClaim)
	c.AllowedClaim = strings.TrimSpace(c.AllowedClaim)
	c.SessionCookie = strings.TrimSpace(c.SessionCookie)
	c.SignedOutPath = strings.TrimSpace(c.SignedOutPath)
	if c.Issuer == "" || c.ClientID == "" || c.RedirectURL == "" {
		return c, ErrInvalidConfig
	}
	if c.ClientAuth == "" {
		c.ClientAuth = ClientAuthBasic
	}
	switch c.ClientAuth {
	case ClientAuthBasic, ClientAuthPost:
	default:
		return c, ErrInvalidConfig
	}
	c.Scopes = normalizeScopes(c.Scopes)
	if c.UsernameClaim == "" {
		c.UsernameClaim = DefaultUsernameClaim
	}
	if c.SessionCookie == "" {
		c.SessionCookie = DefaultSessionCookie
	}
	if c.SessionTTL <= 0 {
		c.SessionTTL = DefaultSessionTTL
	}
	if c.SignedOutPath == "" {
		c.SignedOutPath = DefaultSignedOutPath
	}
	if !strings.HasPrefix(c.SignedOutPath, "/") || strings.HasPrefix(c.SignedOutPath, "//") {
		return c, ErrInvalidConfig
	}
	if c.MaxAge < 0 {
		return c, ErrInvalidConfig
	}
	c.ProviderName = strings.TrimSpace(c.ProviderName)
	if c.ProviderName == "" {
		c.ProviderName = c.Issuer
	}
	c.AdminValues = normalizeValues(c.AdminValues)
	c.AllowedValues = normalizeValues(c.AllowedValues)
	c.ACRValues = normalizeValues(c.ACRValues)
	return c, nil
}

func normalizeScopes(scopes []string) []string {
	out := make([]string, 0, len(scopes)+3)
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" || slices.Contains(out, scope) {
			continue
		}
		out = append(out, scope)
	}
	if len(out) == 0 {
		return []string{"openid", "profile", "email"}
	}
	if !slices.Contains(out, "openid") {
		out = append([]string{"openid"}, out...)
	}
	return out
}

func normalizeValues(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || slices.Contains(out, value) {
			continue
		}
		out = append(out, value)
	}
	return out
}
