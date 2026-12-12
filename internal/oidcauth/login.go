package oidcauth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/sonroyaalmerol/endmin-cli/internal/accounts"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
	"golang.org/x/oauth2"
)

func (p *Provider) LoginHandler(w http.ResponseWriter, r *http.Request) {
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
		Next:     SafeNext(r.URL.Query().Get("next")),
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

func (p *Provider) CallbackHandler(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	if providerErr := query.Get("error"); providerErr != "" {
		description := query.Get("error_description")
		if description == "" {
			return fmt.Errorf("%w: %s", ErrDenied, providerErr)
		}
		return fmt.Errorf("%w: %s: %s", ErrDenied, providerErr, description)
	}
	cookie, err := r.Cookie(flowCookieName)
	if err != nil {
		return ErrInvalidState
	}
	p.clearFlowCookie(w)
	flow, err := p.readFlow(cookie.Value)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(flow.State), []byte(query.Get("state"))) != 1 {
		return ErrInvalidState
	}
	code := query.Get("code")
	if code == "" {
		return ErrInvalidState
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
			return ErrSubjectMismatch
		}
		merged := make(map[string]any, len(userInfo)+len(claims))
		for key, value := range userInfo {
			merged[key] = value
		}
		for key, value := range claims {
			merged[key] = value
		}
		claims = merged
	}
	if p.cfg.AllowedClaim != "" && !claimMatches(claims, p.cfg.AllowedClaim, p.cfg.AllowedValues) {
		return ErrDisallowed
	}
	identity := accounts.Identity{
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
		return ErrDisabled
	}
	sid := claimString(claims, "sid")
	rawIDToken, _ := token.Extra("id_token").(string)
	now := p.now()
	session := accounts.SessionData{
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
	http.Redirect(w, r, SafeNext(flow.Next), http.StatusSeeOther)
	return nil
}

func (p *Provider) verifyLoginToken(ctx context.Context, token *oauth2.Token, flow flowState) (*oidc.IDToken, map[string]any, error) {
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return nil, nil, ErrNoIDToken
	}
	idToken, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, nil, fmt.Errorf("oidcauth: verify the id token: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(flow.Nonce)) != 1 {
		return nil, nil, ErrInvalidNonce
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

func (p *Provider) checkMaxAge(claims map[string]any) error {
	if p.cfg.MaxAge <= 0 {
		return nil
	}
	value, ok := claims["auth_time"]
	if !ok {
		return fmt.Errorf("%w: the id token has no auth_time claim", ErrStaleLogin)
	}
	seconds, ok := value.(float64)
	if !ok {
		return fmt.Errorf("%w: the auth_time claim is not a number", ErrStaleLogin)
	}
	authenticated := time.Unix(int64(seconds), 0)
	if p.now().Sub(authenticated) > p.cfg.MaxAge {
		return fmt.Errorf("%w: the authentication is too old", ErrStaleLogin)
	}
	return nil
}

func (p *Provider) fetchUserInfo(ctx context.Context, token *oauth2.Token) (claims map[string]any, err error) {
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
	defer errs.Join(&err, resp.Body.Close)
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

func (p *Provider) Authenticate(w http.ResponseWriter, r *http.Request) (accounts.User, bool) {
	token := p.sessionToken(r)
	if token == "" {
		return accounts.User{}, false
	}
	user, data, err := p.store.Session(token)
	if err != nil {
		if !errors.Is(err, accounts.ErrNotFound) {
			p.log.Warn("oidcauth: session lookup", "error", err)
		}
		return accounts.User{}, false
	}
	if !data.AccessExpiry.IsZero() && !p.now().Before(data.AccessExpiry) && data.RefreshToken != "" {
		refreshed, ok := p.refresh(r.Context(), token, user, data)
		if !ok {
			return accounts.User{}, false
		}
		user = refreshed
	}
	return user, true
}

func (p *Provider) refresh(ctx context.Context, token string, user accounts.User, data accounts.SessionData) (accounts.User, bool) {
	now := p.now()
	if !p.markRefresh(token, now) {
		return user, true
	}
	source := p.oauth.TokenSource(ctx, &oauth2.Token{RefreshToken: data.RefreshToken})
	refreshed, err := source.Token()
	if err != nil {
		if invalidGrant(err) {
			p.deleteSession(token, user.ID)
			return accounts.User{}, false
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
			return accounts.User{}, false
		}
		data.IDToken = raw
	}
	if err := p.store.UpdateSession(token, data); err != nil {
		p.log.Warn("oidcauth: update the session", "error", err)
	}
	return user, true
}

func (p *Provider) markRefresh(token string, now time.Time) bool {
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	if last, seen := p.refreshes[token]; seen && now.Sub(last) < refreshCooldown {
		return false
	}
	p.refreshes[token] = now
	p.pruneRefreshes(now)
	return true
}

func (p *Provider) pruneRefreshes(now time.Time) {
	for key, at := range p.refreshes {
		if now.Sub(at) >= refreshCooldown {
			delete(p.refreshes, key)
		}
	}
}

func (p *Provider) deleteSession(token, userID string) {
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

func (p *Provider) fail(w http.ResponseWriter, status int, err error) {
	p.log.Error("oidcauth: request failed", "error", err)
	http.Error(w, http.StatusText(status), status)
}
