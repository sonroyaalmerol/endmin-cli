package configops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agyoauth"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	agyLoginTTL     = 10 * time.Minute
	agyExchangeWait = 20 * time.Second
	maxAgyToken     = 64 * 1024
)

var (
	errAgyUnavailable = errors.New("configops: antigravity sign-in is not available")
	errAgyNetwork     = errors.New("configops: could not reach Google")
)

func AgyTokenPath(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

func AgyErrorMessage(err error) string {
	switch {
	case errors.Is(err, agyoauth.ErrStateMismatch):
		return "This code belongs to a different sign-in attempt"
	case errors.Is(err, agyoauth.ErrCodeRejected):
		return "Google rejected the code (expired or already used)"
	case errors.Is(err, agyoauth.ErrUnavailable):
		return "Google sign-in is not configured; set ENDMIN_ANTIGRAVITY_CLIENT_SECRET"
	case errors.Is(err, agyoauth.ErrNoRefreshToken):
		return "Google did not return a refresh token; sign in again"
	case errors.Is(err, errAgyUnavailable):
		return "antigravity sign-in is not available"
	case errors.Is(err, errAgyNetwork):
		return "Could not reach Google"
	default:
		return strings.TrimPrefix(err.Error(), "configops: ")
	}
}

func wrapAgyExchange(err error) error {
	for _, sentinel := range []error{agyoauth.ErrStateMismatch, agyoauth.ErrCodeRejected, agyoauth.ErrUnavailable, agyoauth.ErrNoRefreshToken} {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	return fmt.Errorf("%w: %w", errAgyNetwork, err)
}

func (s *Service) AgyLoginAvailable() bool {
	if s.OAuth == nil {
		return false
	}
	_, err := s.OAuth.Credentials()
	return err == nil
}

func (s *Service) AgyStart() (string, error) {
	s.defaults()
	if s.OAuth == nil {
		return "", errAgyUnavailable
	}
	creds, err := s.OAuth.Credentials()
	if err != nil {
		return "", errAgyUnavailable
	}
	pending, err := agyoauth.NewPending(s.Now(), agyLoginTTL)
	if err != nil {
		return "", fmt.Errorf("configops: start the antigravity sign-in: %w", err)
	}
	s.mu.Lock()
	s.pending = &pending
	s.mu.Unlock()
	return agyoauth.AuthCodeURL(creds, pending), nil
}

func (s *Service) AgyComplete(ctx context.Context, code string) (string, error) {
	s.defaults()
	if s.OAuth == nil {
		return "", errAgyUnavailable
	}
	creds, err := s.OAuth.Credentials()
	if err != nil {
		return "", errAgyUnavailable
	}
	pending, ok := s.agyPending()
	if !ok {
		return "", fmt.Errorf("configops: start the antigravity sign-in first")
	}
	normalized, err := agyoauth.NormalizeCode(code, pending.State)
	if err != nil {
		s.clearAgyPending(pending.State, err)
		return "", err
	}
	exchange := s.exchange
	if exchange == nil {
		exchange = agyoauth.Exchange
	}
	exchangeCtx, cancel := context.WithTimeout(ctx, agyExchangeWait)
	defer cancel()
	token, err := exchange(exchangeCtx, s.Doer, creds, normalized, pending.Verifier)
	if err != nil {
		s.clearAgyPending(pending.State, err)
		return "", wrapAgyExchange(err)
	}
	data, err := token.Marshal()
	if err != nil {
		return "", fmt.Errorf("configops: encode the antigravity token: %w", err)
	}
	path, err := s.agyPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("configops: prepare the token folder: %w", err)
	}
	if err := base.WriteFileAtomic(path, data, 0o600); err != nil {
		return "", fmt.Errorf("configops: save the token: %w", err)
	}
	s.clearAgyPending(pending.State, nil)
	return agyoauth.Email(token.IDToken), nil
}

func (s *Service) AgySaveToken(raw string) error {
	value := strings.TrimSpace(raw)
	switch {
	case value == "":
		return fmt.Errorf("configops: paste the antigravity token first")
	case len(value) > maxAgyToken:
		return fmt.Errorf("configops: the token exceeds the 64 KiB limit")
	}
	path, err := s.agyPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("configops: prepare the token folder: %w", err)
	}
	if err := base.WriteFileAtomic(path, []byte(value), 0o600); err != nil {
		return fmt.Errorf("configops: save the token: %w", err)
	}
	return nil
}

func (s *Service) AgyConnected() bool {
	if strings.TrimSpace(s.Home) == "" {
		return false
	}
	_, err := os.Stat(AgyTokenPath(s.Home))
	return err == nil
}

func (s *Service) AgyIdentity() string {
	if strings.TrimSpace(s.Home) == "" {
		return ""
	}
	file, err := os.Open(AgyTokenPath(s.Home))
	if err != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(file, maxAgyToken))
	closeErr := file.Close()
	if err != nil || closeErr != nil {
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

func (s *Service) AgyLogout() error {
	if strings.TrimSpace(s.Home) == "" {
		return nil
	}
	if err := os.Remove(AgyTokenPath(s.Home)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("configops: remove the antigravity token: %w", err)
	}
	return nil
}

func (s *Service) agyPath() (string, error) {
	if strings.TrimSpace(s.Home) == "" {
		return "", errAgyUnavailable
	}
	return AgyTokenPath(s.Home), nil
}

func (s *Service) agyPending() (agyoauth.Pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		return agyoauth.Pending{}, false
	}
	if s.pending.Expired(s.Now()) {
		s.pending = nil
		return agyoauth.Pending{}, false
	}
	return *s.pending, true
}

func (s *Service) clearAgyPending(state string, err error) {
	if err != nil && !errors.Is(err, agyoauth.ErrCodeRejected) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil && s.pending.State == state {
		s.pending = nil
	}
}
