package webui

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"golang.org/x/oauth2"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func (p *OIDCProvider) LoginHandler(w http.ResponseWriter, r *http.Request) {
	state, err := randomValue()
	if err != nil {
		p.fail(w, http.StatusInternalServerError, err)
		return
	}
	nonce, err := randomValue()
	if err != nil {
		p.fail(w, http.StatusInternalServerError, err)
		return
	}
	verifier, err := randomValue()
	if err != nil {
		p.fail(w, http.StatusInternalServerError, err)
		return
	}
	flow := flowState{
		State:    state,
		Nonce:    nonce,
		Verifier: verifier,
		Next:     OIDCSafeNext(r.URL.Query().Get("next")),
		Expires:  p.now().Add(flowTTL).Unix(),
	}
	if err := p.setFlowCookie(w, flow); err != nil {
		p.fail(w, http.StatusInternalServerError, err)
		return
	}
	options := []oauth2.AuthCodeOption{
		oidc.Nonce(nonce),
		oauth2.SetAuthURLParam("code_challenge", pkceChallenge(verifier)),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	}
	if p.cfg.Prompt != "" {
		options = append(options, oauth2.SetAuthURLParam("prompt", p.cfg.Prompt))
	}
	if p.cfg.MaxAge > 0 {
		options = append(options, oauth2.SetAuthURLParam("max_age", fmt.Sprintf("%d", int64(p.cfg.MaxAge/time.Second))))
	}
	if len(p.cfg.ACRValues) > 0 {
		options = append(options, oauth2.SetAuthURLParam("acr_values", strings.Join(p.cfg.ACRValues, " ")))
	}
	http.Redirect(w, r, p.oauth.AuthCodeURL(state, options...), http.StatusFound)
}

func (p *OIDCProvider) CallbackHandler(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	if providerErr := query.Get("error"); providerErr != "" {
		description := query.Get("error_description")
		if description == "" {
			return fmt.Errorf("%w: %s", ErrOIDCDenied, providerErr)
		}
		return fmt.Errorf("%w: %s: %s", ErrOIDCDenied, providerErr, description)
	}
	cookie, err := r.Cookie(flowCookieName)
	if err != nil {
		return ErrOIDCInvalidState
	}
	p.clearFlowCookie(w)
	flow, err := p.readFlow(cookie.Value)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(flow.State), []byte(query.Get("state"))) != 1 {
		return ErrOIDCInvalidState
	}
	code := query.Get("code")
	if code == "" {
		return ErrOIDCInvalidState
	}
	token, err := p.oauth.Exchange(r.Context(), code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		return fmt.Errorf("oidcauth: exchange the authorization code: %w", err)
	}
	idToken, claims, err := p.verifyLoginToken(r.Context(), token, flow)
	if err != nil {
		return err
	}
	if err := p.checkMaxAge(claims); err != nil {
		return err
	}
	if p.userInfoURL != "" {
		userInfo, err := p.fetchUserInfo(r.Context(), token)
		if err != nil {
			return err
		}
		subject := claimString(userInfo, "sub")
		if subject != idToken.Subject {
			return ErrOIDCSubjectMismatch
		}
		merged := make(map[string]any, len(userInfo)+len(claims))
		maps.Copy(merged, userInfo)
		maps.Copy(merged, claims)
		claims = merged
	}
	if p.cfg.AllowedClaim != "" && !claimMatches(claims, p.cfg.AllowedClaim, p.cfg.AllowedValues) {
		return ErrOIDCDisallowed
	}
	identity := Identity{
		Issuer:   idToken.Issuer,
		Subject:  idToken.Subject,
		Username: claimString(claims, p.cfg.UsernameClaim),
		Email:    claimString(claims, "email"),
		Name:     claimString(claims, "name"),
	}
	if p.cfg.AdminClaim != "" {
		admin := claimMatches(claims, p.cfg.AdminClaim, p.cfg.AdminValues)
		identity.Admin = &admin
	}
	user, err := p.store.UpsertIdentity(identity)
	if err != nil {
		return err
	}
	if user.Disabled {
		return ErrOIDCDisabled
	}
	sid := claimString(claims, "sid")
	rawIDToken, _ := token.Extra("id_token").(string)
	now := p.now()
	session := AccountSessionData{
		UserID:       user.ID,
		IDToken:      rawIDToken,
		RefreshToken: token.RefreshToken,
		SID:          sid,
		Expires:      now.Add(p.cfg.SessionTTL),
		AccessExpiry: token.Expiry,
	}
	sessionToken, err := p.store.CreateSession(session)
	if err != nil {
		return err
	}
	p.setSessionCookie(w, sessionToken)
	http.Redirect(w, r, OIDCSafeNext(flow.Next), http.StatusSeeOther)
	return nil
}

func (p *OIDCProvider) verifyLoginToken(ctx context.Context, token *oauth2.Token, flow flowState) (*oidc.IDToken, map[string]any, error) {
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return nil, nil, ErrOIDCNoIDToken
	}
	idToken, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, nil, fmt.Errorf("oidcauth: verify the id token: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(flow.Nonce)) != 1 {
		return nil, nil, ErrOIDCInvalidNonce
	}
	if idToken.AccessTokenHash != "" {
		if err := idToken.VerifyAccessToken(token.AccessToken); err != nil {
			return nil, nil, fmt.Errorf("oidcauth: verify the access token hash: %w", err)
		}
	}
	claims := map[string]any{}
	if err := idToken.Claims(&claims); err != nil {
		return nil, nil, fmt.Errorf("oidcauth: decode the id token claims: %w", err)
	}
	return idToken, claims, nil
}

func (p *OIDCProvider) checkMaxAge(claims map[string]any) error {
	if p.cfg.MaxAge <= 0 {
		return nil
	}
	value, ok := claims["auth_time"]
	if !ok {
		return fmt.Errorf("%w: the id token has no auth_time claim", ErrOIDCStaleLogin)
	}
	seconds, ok := value.(float64)
	if !ok {
		return fmt.Errorf("%w: the auth_time claim is not a number", ErrOIDCStaleLogin)
	}
	authenticated := time.Unix(int64(seconds), 0)
	if p.now().Sub(authenticated) > p.cfg.MaxAge {
		return fmt.Errorf("%w: the authentication is too old", ErrOIDCStaleLogin)
	}
	return nil
}

func (p *OIDCProvider) fetchUserInfo(ctx context.Context, token *oauth2.Token) (claims map[string]any, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.userInfoURL, nil)
	if err != nil {
		return nil, fmt.Errorf("oidcauth: build the userinfo request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Accept", "application/json")
	client := oauth2.NewClient(ctx, oauth2.StaticTokenSource(token))
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("oidcauth: fetch userinfo: %w", err)
	}
	defer base.JoinErr(&err, resp.Body.Close)
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return nil, fmt.Errorf("oidcauth: read userinfo: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oidcauth: userinfo returned %s", resp.Status)
	}
	if err := json.Unmarshal(body, &claims); err != nil {
		return nil, fmt.Errorf("oidcauth: decode userinfo: %w", err)
	}
	return claims, nil
}

func (p *OIDCProvider) Authenticate(w http.ResponseWriter, r *http.Request) (User, bool) {
	token := p.sessionToken(r)
	if token == "" {
		return User{}, false
	}
	user, data, err := p.store.Session(token)
	if err != nil {
		if !errors.Is(err, ErrAccountNotFound) {
			p.log.Warn("oidcauth: session lookup", "error", err)
		}
		return User{}, false
	}
	if !data.AccessExpiry.IsZero() && !p.now().Before(data.AccessExpiry) && data.RefreshToken != "" {
		refreshed, ok := p.refresh(r.Context(), token, user, data)
		if !ok {
			return User{}, false
		}
		user = refreshed
	}
	return user, true
}

func (p *OIDCProvider) refresh(ctx context.Context, token string, user User, data AccountSessionData) (User, bool) {
	now := p.now()
	if !p.markRefresh(token, now) {
		return user, true
	}
	source := p.oauth.TokenSource(ctx, &oauth2.Token{RefreshToken: data.RefreshToken})
	refreshed, err := source.Token()
	if err != nil {
		if invalidGrant(err) {
			p.deleteSession(token, user.ID)
			return User{}, false
		}
		p.log.Warn("oidcauth: refresh the access token", "error", err)
		return user, true
	}
	if refreshed.Expiry.IsZero() {
		data.AccessExpiry = now.Add(time.Minute)
	} else {
		data.AccessExpiry = refreshed.Expiry
	}
	if refreshed.RefreshToken != "" {
		data.RefreshToken = refreshed.RefreshToken
	}
	if raw, ok := refreshed.Extra("id_token").(string); ok && raw != "" {
		idToken, err := p.verifier.Verify(ctx, raw)
		if err != nil || idToken.Subject != user.Subject {
			p.deleteSession(token, user.ID)
			return User{}, false
		}
		data.IDToken = raw
	}
	if err := p.store.UpdateSession(token, data); err != nil {
		p.log.Warn("oidcauth: update the session", "error", err)
	}
	return user, true
}

func (p *OIDCProvider) markRefresh(token string, now time.Time) bool {
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	if last, seen := p.refreshes[token]; seen && now.Sub(last) < refreshCooldown {
		return false
	}
	p.refreshes[token] = now
	p.pruneRefreshes(now)
	return true
}

func (p *OIDCProvider) pruneRefreshes(now time.Time) {
	for key, at := range p.refreshes {
		if now.Sub(at) >= refreshCooldown {
			delete(p.refreshes, key)
		}
	}
}

func (p *OIDCProvider) deleteSession(token, userID string) {
	if err := p.store.DeleteSession(token); err != nil {
		p.log.Warn("oidcauth: delete the session", "error", err)
	}
	p.refreshMu.Lock()
	delete(p.refreshes, token)
	p.refreshMu.Unlock()
	p.endSession(userID)
}

func invalidGrant(err error) bool {
	var retrieve *oauth2.RetrieveError
	if !errors.As(err, &retrieve) {
		return false
	}
	return retrieve.ErrorCode == "invalid_grant"
}

func (p *OIDCProvider) fail(w http.ResponseWriter, status int, err error) {
	p.log.Error("oidcauth: request failed", "error", err)
	http.Error(w, http.StatusText(status), status)
}

func (p *OIDCProvider) Logout(w http.ResponseWriter, r *http.Request) {
	token := p.sessionToken(r)
	var user User
	var data AccountSessionData
	known := false
	if token != "" {
		if storedUser, storedData, err := p.store.Session(token); err == nil {
			user, data, known = storedUser, storedData, true
		}
		if err := p.store.DeleteSession(token); err != nil {
			p.log.Warn("oidcauth: delete the session", "error", err)
		}
	}
	p.refreshMu.Lock()
	delete(p.refreshes, token)
	p.refreshMu.Unlock()
	p.clearSessionCookie(w)
	if known {
		p.endSession(user.ID)
	}
	if p.endSessionURL != "" && known && data.IDToken != "" {
		target, err := url.Parse(p.endSessionURL)
		if err != nil {
			http.Redirect(w, r, p.cfg.SignedOutPath, http.StatusSeeOther)
			return
		}
		query := target.Query()
		query.Set("id_token_hint", data.IDToken)
		query.Set("client_id", p.cfg.ClientID)
		if p.cfg.PostLogoutRedirectURL != "" {
			query.Set("post_logout_redirect_uri", p.cfg.PostLogoutRedirectURL)
		}
		if state, err := randomValue(); err == nil {
			query.Set("state", state)
		}
		target.RawQuery = query.Encode()
		http.Redirect(w, r, target.String(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, p.cfg.SignedOutPath, http.StatusSeeOther)
}

func (p *OIDCProvider) BackChannelLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := r.ParseForm(); err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	raw := r.PostForm.Get("logout_token")
	if raw == "" {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	token, err := p.verifier.VerifyLogout(r.Context(), raw)
	if err != nil {
		p.log.Warn("oidcauth: reject the logout token", "error", err)
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	if token.IssuedAt.IsZero() || token.IssuedAt.Before(p.now().Add(-backchannelFreshness)) {
		p.log.Warn("oidcauth: reject a stale logout token")
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	if !p.acceptJTI(token.TokenID) {
		p.log.Warn("oidcauth: reject a replayed logout token")
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	users, err := p.revokeLogoutToken(token.Issuer, token.SessionID, token.Subject)
	if err != nil {
		p.log.Warn("oidcauth: revoke the sessions", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	for _, userID := range users {
		p.endSession(userID)
	}
	w.WriteHeader(http.StatusOK)
}

func (p *OIDCProvider) FrontChannelLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Del("X-Frame-Options")
	w.Header().Set("Content-Security-Policy", "frame-ancestors *")
	issuer := r.URL.Query().Get("iss")
	sid := r.URL.Query().Get("sid")
	if issuer == p.cfg.Issuer && sid != "" {
		users, err := p.store.RevokeBySID(issuer, sid)
		if err != nil {
			p.log.Warn("oidcauth: revoke the sessions", "error", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		for _, userID := range users {
			p.endSession(userID)
		}
	}
	w.WriteHeader(http.StatusOK)
}

func (p *OIDCProvider) revokeLogoutToken(issuer, sid, subject string) ([]string, error) {
	var users []string
	if sid != "" {
		affected, err := p.store.RevokeBySID(issuer, sid)
		if err != nil {
			return nil, fmt.Errorf("oidcauth: revoke by sid: %w", err)
		}
		users = append(users, affected...)
	}
	if subject != "" {
		affected, err := p.store.RevokeBySubject(issuer, subject)
		if err != nil {
			return nil, fmt.Errorf("oidcauth: revoke by subject: %w", err)
		}
		users = append(users, affected...)
	}
	return users, nil
}

func (p *OIDCProvider) acceptJTI(jti string) bool {
	if jti == "" {
		return false
	}
	now := p.now()
	p.replayMu.Lock()
	defer p.replayMu.Unlock()
	for key, expires := range p.replay {
		if !now.Before(expires) {
			delete(p.replay, key)
		}
	}
	if _, seen := p.replay[jti]; seen {
		return false
	}
	p.replay[jti] = now.Add(replayTTL)
	return true
}

const antigravityLoginTTL = 10 * time.Minute

func (s *Server) agyLoginGate(w http.ResponseWriter, r *http.Request) (string, settings.AgyCredentials, bool) {
	home := s.antigravityHome()
	if home == "" {
		s.fail(w, r, http.StatusNotFound, "Antigravity sign-in is not available")
		return "", settings.AgyCredentials{}, false
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return "", settings.AgyCredentials{}, false
	}
	if s.opts.AntigravityOAuth == nil {
		return home, settings.AgyCredentials{}, false
	}
	creds, err := s.opts.AntigravityOAuth.Credentials()
	if err != nil {
		return home, settings.AgyCredentials{}, false
	}
	return home, creds, true
}

func (s *Server) antigravityLoginAvailable() bool {
	if s.opts.AntigravityOAuth == nil {
		return false
	}
	_, err := s.opts.AntigravityOAuth.Credentials()
	return err == nil
}

func (s *Server) antigravityIdentity(home string) string {
	file, err := os.Open(settings.AgyTokenPath(home))
	if err != nil {
		return ""
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			s.log.Warn("antigravity identity close failed", "error", closeErr)
		}
	}()
	data, err := io.ReadAll(io.LimitReader(file, maxAntigravityToken))
	if err != nil {
		return ""
	}
	var payload struct {
		IDToken string `json:"id_token"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return ""
	}
	return settings.AgyEmail(payload.IDToken)
}

func (s *Server) antigravityDoer() settings.AgyDoer {
	if s.opts.Tenant != nil && s.opts.Tenant.Egress != nil {
		return s.opts.Tenant.Egress.Client()
	}
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (s *Server) antigravityPending() (settings.AgyPending, bool) {
	s.agyMu.Lock()
	defer s.agyMu.Unlock()
	if s.agyPending == nil {
		return settings.AgyPending{}, false
	}
	if s.agyPending.Expired(s.now()) {
		s.agyPending = nil
		return settings.AgyPending{}, false
	}
	return *s.agyPending, true
}

func (s *Server) clearAntigravityPending(state string) {
	s.agyMu.Lock()
	defer s.agyMu.Unlock()
	if s.agyPending != nil && s.agyPending.State == state {
		s.agyPending = nil
	}
}

func agyLoginMessage(err error) (string, string) {
	switch {
	case errors.Is(err, settings.ErrAgyStateMismatch):
		return "This code belongs to a different sign-in attempt", "state"
	case errors.Is(err, settings.ErrAgyCodeRejected):
		return "Google rejected the code (expired or already used)", "rejected"
	case errors.Is(err, settings.ErrAgyUnavailable):
		return "Google sign-in is not configured on this server; ask the operator.", "unavailable"
	case errors.Is(err, settings.ErrAgyNoRefreshToken):
		return "Google did not return a refresh token; sign in again", "refresh"
	default:
		return "Could not reach Google", "network"
	}
}

func (s *Server) handleAntigravityLogin(w http.ResponseWriter, r *http.Request) {
	home, creds, ok := s.agyLoginGate(w, r)
	if home == "" {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !ok {
		http.Redirect(w, r, "/config?agy=unavailable", http.StatusSeeOther)
		return
	}
	pending, err := settings.NewAgyPending(s.now(), antigravityLoginTTL)
	if err != nil {
		s.log.Warn("antigravity google sign-in failed", "kind", "pending")
		http.Redirect(w, r, "/config?agy=unavailable", http.StatusSeeOther)
		return
	}
	s.agyMu.Lock()
	s.agyPending = &pending
	s.agyMu.Unlock()
	http.Redirect(w, r, settings.AgyAuthCodeURL(creds, pending), http.StatusFound)
}

func (s *Server) handleAntigravityLoginComplete(w http.ResponseWriter, r *http.Request) {
	home, creds, ok := s.agyLoginGate(w, r)
	if home == "" {
		return
	}
	if !ok {
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Google sign-in is not configured on this server; ask the operator.", "")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderAntigravityCard(w, r, http.StatusBadRequest, "Invalid form", "")
		return
	}
	pending, ok := s.antigravityPending()
	if !ok {
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Sign-in expired, click Sign in with Google again", "")
		return
	}
	code, err := settings.AgyNormalizeCode(r.FormValue("code"), pending.State)
	if err != nil {
		if errors.Is(err, settings.ErrAgyCodeRejected) {
			s.clearAntigravityPending(pending.State)
		}
		message, kind := agyLoginMessage(err)
		if !errors.Is(err, settings.ErrAgyStateMismatch) && !errors.Is(err, settings.ErrAgyCodeRejected) {
			message = "Paste the code shown after signing in."
			kind = "code"
		}
		s.log.Warn("antigravity google sign-in failed", "kind", kind)
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, message, "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	token, err := settings.AgyExchange(ctx, s.antigravityDoer(), creds, code, pending.Verifier)
	if err != nil {
		if errors.Is(err, settings.ErrAgyCodeRejected) {
			s.clearAntigravityPending(pending.State)
		}
		message, kind := agyLoginMessage(err)
		s.log.Warn("antigravity google sign-in failed", "kind", kind)
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, message, "")
		return
	}
	data, err := token.Marshal()
	if err != nil {
		s.log.Warn("antigravity google sign-in failed", "kind", "marshal")
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Could not save the sign-in.", "")
		return
	}
	path := settings.AgyTokenPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.log.Warn("antigravity google sign-in failed", "kind", "folder")
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Could not prepare the token folder: "+err.Error(), "")
		return
	}
	if err := base.WriteFileAtomic(path, data, 0o600); err != nil {
		s.log.Warn("antigravity google sign-in failed", "kind", "write")
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Could not save the token: "+err.Error(), "")
		return
	}
	s.clearAntigravityPending(pending.State)
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	}
	message := "Connected."
	if email := settings.AgyEmail(token.IDToken); email != "" {
		message = "Connected as " + email + "."
	}
	s.renderAntigravityCard(w, r, http.StatusOK, "", message)
}

const (
	filePerm = 0o600
	idLen    = 32

	nsUsers      = "users"
	nsIdentities = "identities"
	nsSessions   = "sessions"
)

var (
	ErrAccountNotFound = errors.New("accounts: not found")
	ErrLastAdmin       = errors.New("accounts: the last administrator cannot be removed")
	ErrInvalidIdentity = errors.New("accounts: the identity is incomplete")
	ErrInvalidSession  = errors.New("accounts: the session is incomplete")
)

type User struct {
	ID        string    `json:"id"`
	Issuer    string    `json:"issuer"`
	Subject   string    `json:"subject"`
	Username  string    `json:"username"`
	Email     string    `json:"email,omitempty"`
	Name      string    `json:"name,omitempty"`
	Admin     bool      `json:"admin"`
	Disabled  bool      `json:"disabled"`
	Created   time.Time `json:"created"`
	LastLogin time.Time `json:"lastLogin"`
}

type Identity struct {
	Issuer   string
	Subject  string
	Username string
	Email    string
	Name     string
	Admin    *bool
}

type AccountSessionData struct {
	UserID       string    `json:"userId"`
	IDToken      string    `json:"idToken,omitempty"`
	RefreshToken string    `json:"refreshToken,omitempty"`
	SID          string    `json:"sid,omitempty"`
	Expires      time.Time `json:"expires"`
	AccessExpiry time.Time `json:"accessExpiry"`
}

type AccountStore struct {
	db  *base.DB
	now func() time.Time
}

func OpenAccountStore(path string) (*AccountStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("accounts: the database path is required")
	}
	db, err := base.OpenDB(path)
	if err != nil {
		return nil, fmt.Errorf("accounts: open %s: %w", path, err)
	}
	if err := base.RestrictFilePerm(path, filePerm); err != nil {
		return nil, errors.Join(fmt.Errorf("accounts: restrict %s: %w", path, err), closeDB(db))
	}
	return &AccountStore{db: db, now: time.Now}, nil
}

func (s *AccountStore) Close() error {
	if s == nil {
		return nil
	}
	return closeDB(s.db)
}

func closeDB(db *base.DB) error {
	if db == nil {
		return nil
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("accounts: close: %w", err)
	}
	return nil
}

func (s *AccountStore) SetClock(now func() time.Time) {
	if now != nil {
		s.now = now
	}
}

func IdentityID(issuer, subject string) string {
	sum := sha256.Sum256([]byte(issuer + "\x00" + subject))
	return hex.EncodeToString(sum[:])[:idLen]
}

func accountsIdentityKey(issuer, subject string) string {
	return issuer + "|" + subject
}

func displayUsername(username, email, subject string) string {
	for _, value := range []string{username, email, subject} {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (s *AccountStore) UpsertIdentity(identity Identity) (User, error) {
	issuer := strings.TrimSpace(identity.Issuer)
	subject := strings.TrimSpace(identity.Subject)
	if issuer == "" || subject == "" {
		return User{}, ErrInvalidIdentity
	}
	id := IdentityID(issuer, subject)
	now := s.now().UTC()
	username := displayUsername(identity.Username, identity.Email, subject)
	var user User
	err := s.db.Update(func(tx *base.Tx) error {
		raw, ok := tx.Get(nsUsers, id)
		if !ok {
			record := userRecord{
				ID:        id,
				Issuer:    issuer,
				Subject:   subject,
				Username:  username,
				Email:     strings.TrimSpace(identity.Email),
				Name:      strings.TrimSpace(identity.Name),
				Created:   now,
				LastLogin: now,
			}
			if identity.Admin == nil {
				count := 0
				err := tx.Scan(nsUsers, "", func(string, []byte) error {
					count++
					return nil
				})
				if err != nil {
					return err
				}
				record.Admin = count == 0
			} else {
				record.Admin = *identity.Admin
			}
			if err := putJSON(tx, nsUsers, id, record); err != nil {
				return err
			}
			if err := tx.Put(nsIdentities, accountsIdentityKey(issuer, subject), []byte(id)); err != nil {
				return err
			}
			user = record.user()
			return nil
		}
		var record userRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return fmt.Errorf("accounts: decode user %s: %w", id, err)
		}
		record.Username = username
		record.Email = strings.TrimSpace(identity.Email)
		record.Name = strings.TrimSpace(identity.Name)
		record.LastLogin = now
		if identity.Admin != nil {
			record.Admin = *identity.Admin
		}
		if err := putJSON(tx, nsUsers, id, record); err != nil {
			return err
		}
		user = record.user()
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return user, nil
}

func (s *AccountStore) User(id string) (User, error) {
	if strings.TrimSpace(id) == "" {
		return User{}, ErrAccountNotFound
	}
	var record userRecord
	found := false
	err := s.db.View(func(tx *base.Tx) error {
		raw, ok := tx.Get(nsUsers, id)
		if !ok {
			return nil
		}
		if err := json.Unmarshal(raw, &record); err != nil {
			return fmt.Errorf("accounts: decode user %s: %w", id, err)
		}
		found = true
		return nil
	})
	if err != nil {
		return User{}, err
	}
	if !found {
		return User{}, ErrAccountNotFound
	}
	return record.user(), nil
}

func (s *AccountStore) Users() ([]User, error) {
	records := []userRecord{}
	err := s.db.View(func(tx *base.Tx) error {
		return tx.Scan(nsUsers, "", func(key string, raw []byte) error {
			var record userRecord
			if err := json.Unmarshal(raw, &record); err != nil {
				return fmt.Errorf("accounts: decode user %s: %w", key, err)
			}
			records = append(records, record)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(records, func(a, b userRecord) int {
		return strings.Compare(strings.ToLower(a.Username), strings.ToLower(b.Username))
	})
	out := make([]User, 0, len(records))
	for _, record := range records {
		out = append(out, record.user())
	}
	return out, nil
}

func (s *AccountStore) Count() (int, error) {
	count := 0
	err := s.db.View(func(tx *base.Tx) error {
		return tx.Scan(nsUsers, "", func(string, []byte) error {
			count++
			return nil
		})
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func (s *AccountStore) SetDisabled(id string, disabled bool) error {
	return s.db.Update(func(tx *base.Tx) error {
		record, err := loadUser(tx, id)
		if err != nil {
			return err
		}
		if record.Disabled == disabled {
			return nil
		}
		if disabled {
			if err := ensureOtherAdmin(tx, id, record.Admin); err != nil {
				return err
			}
		}
		record.Disabled = disabled
		if err := putJSON(tx, nsUsers, id, record); err != nil {
			return err
		}
		if disabled {
			return deleteSessions(tx, id)
		}
		return nil
	})
}

func (s *AccountStore) SetAdmin(id string, admin bool) error {
	return s.db.Update(func(tx *base.Tx) error {
		record, err := loadUser(tx, id)
		if err != nil {
			return err
		}
		if record.Admin == admin {
			return nil
		}
		if !admin {
			if err := ensureOtherAdmin(tx, id, record.Admin); err != nil {
				return err
			}
		}
		record.Admin = admin
		return putJSON(tx, nsUsers, id, record)
	})
}

func ensureOtherAdmin(tx *base.Tx, id string, admin bool) error {
	if !admin {
		return nil
	}
	found := false
	err := tx.Scan(nsUsers, "", func(key string, raw []byte) error {
		if found || key == id {
			return nil
		}
		var record userRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return fmt.Errorf("accounts: decode user %s: %w", key, err)
		}
		if record.Admin && !record.Disabled {
			found = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !found {
		return ErrLastAdmin
	}
	return nil
}

func loadUser(tx *base.Tx, id string) (userRecord, error) {
	raw, ok := tx.Get(nsUsers, id)
	if !ok {
		return userRecord{}, ErrAccountNotFound
	}
	var record userRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return userRecord{}, fmt.Errorf("accounts: decode user %s: %w", id, err)
	}
	return record, nil
}

func putJSON(tx *base.Tx, bucket, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("accounts: encode %s: %w", key, err)
	}
	return tx.Put(bucket, key, raw)
}

type userRecord struct {
	ID        string    `json:"id"`
	Issuer    string    `json:"issuer"`
	Subject   string    `json:"subject"`
	Username  string    `json:"username"`
	Email     string    `json:"email,omitempty"`
	Name      string    `json:"name,omitempty"`
	Admin     bool      `json:"admin"`
	Disabled  bool      `json:"disabled"`
	Created   time.Time `json:"created"`
	LastLogin time.Time `json:"lastLogin"`
}

func (r userRecord) user() User {
	return User(r)
}
