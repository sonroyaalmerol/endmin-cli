package oidcauth

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/sonroyaalmerol/endmin-cli/internal/accounts"
)

func (p *Provider) Logout(w http.ResponseWriter, r *http.Request) {
	token := p.sessionToken(r)
	var user accounts.User
	var data accounts.SessionData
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

func (p *Provider) BackChannelLogout(w http.ResponseWriter, r *http.Request) {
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

func (p *Provider) FrontChannelLogout(w http.ResponseWriter, r *http.Request) {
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

func (p *Provider) revokeLogoutToken(issuer, sid, subject string) ([]string, error) {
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

func (p *Provider) acceptJTI(jti string) bool {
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
