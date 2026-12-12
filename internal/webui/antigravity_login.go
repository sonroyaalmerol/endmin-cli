package webui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agyoauth"
	"github.com/sonroyaalmerol/endmin-cli/internal/atomicfile"
)

const antigravityLoginTTL = 10 * time.Minute

func (s *Server) agyLoginGate(w http.ResponseWriter, r *http.Request) (string, agyoauth.Credentials, bool) {
	home := s.antigravityHome()
	if home == "" {
		s.fail(w, r, http.StatusNotFound, "Antigravity sign-in is not available")
		return "", agyoauth.Credentials{}, false
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return "", agyoauth.Credentials{}, false
	}
	if s.opts.AntigravityOAuth == nil {
		return home, agyoauth.Credentials{}, false
	}
	creds, err := s.opts.AntigravityOAuth.Credentials()
	if err != nil {
		return home, agyoauth.Credentials{}, false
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
	file, err := os.Open(antigravityTokenPath(home))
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
	return agyoauth.Email(payload.IDToken)
}

func (s *Server) antigravityDoer() agyoauth.Doer {
	if s.opts.Tenant != nil && s.opts.Tenant.Egress != nil {
		return s.opts.Tenant.Egress.Client()
	}
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (s *Server) antigravityPending() (agyoauth.Pending, bool) {
	s.agyMu.Lock()
	defer s.agyMu.Unlock()
	if s.agyPending == nil {
		return agyoauth.Pending{}, false
	}
	if s.agyPending.Expired(s.now()) {
		s.agyPending = nil
		return agyoauth.Pending{}, false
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
	case errors.Is(err, agyoauth.ErrStateMismatch):
		return "This code belongs to a different sign-in attempt", "state"
	case errors.Is(err, agyoauth.ErrCodeRejected):
		return "Google rejected the code (expired or already used)", "rejected"
	case errors.Is(err, agyoauth.ErrUnavailable):
		return "Google sign-in is not configured on this server; ask the operator.", "unavailable"
	case errors.Is(err, agyoauth.ErrNoRefreshToken):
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
	pending, err := agyoauth.NewPending(s.now(), antigravityLoginTTL)
	if err != nil {
		s.log.Warn("antigravity google sign-in failed", "kind", "pending")
		http.Redirect(w, r, "/config?agy=unavailable", http.StatusSeeOther)
		return
	}
	s.agyMu.Lock()
	s.agyPending = &pending
	s.agyMu.Unlock()
	http.Redirect(w, r, agyoauth.AuthCodeURL(creds, pending), http.StatusFound)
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
	code, err := agyoauth.NormalizeCode(r.FormValue("code"), pending.State)
	if err != nil {
		if errors.Is(err, agyoauth.ErrCodeRejected) {
			s.clearAntigravityPending(pending.State)
		}
		message, kind := agyLoginMessage(err)
		if !errors.Is(err, agyoauth.ErrStateMismatch) && !errors.Is(err, agyoauth.ErrCodeRejected) {
			message = "Paste the code shown after signing in."
			kind = "code"
		}
		s.log.Warn("antigravity google sign-in failed", "kind", kind)
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, message, "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	token, err := agyoauth.Exchange(ctx, s.antigravityDoer(), creds, code, pending.Verifier)
	if err != nil {
		if errors.Is(err, agyoauth.ErrCodeRejected) {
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
	path := antigravityTokenPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.log.Warn("antigravity google sign-in failed", "kind", "folder")
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Could not prepare the token folder: "+err.Error(), "")
		return
	}
	if err := atomicfile.Write(path, data, 0o600); err != nil {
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
	if email := agyoauth.Email(token.IDToken); email != "" {
		message = "Connected as " + email + "."
	}
	s.renderAntigravityCard(w, r, http.StatusOK, "", message)
}
