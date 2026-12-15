package settings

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
	case errors.Is(err, ErrAgyStateMismatch):
		return "This code belongs to a different sign-in attempt"
	case errors.Is(err, ErrAgyCodeRejected):
		return "Google rejected the code (expired or already used)"
	case errors.Is(err, ErrAgyUnavailable):
		return "Google sign-in is not configured; set ENDMIN_ANTIGRAVITY_CLIENT_SECRET"
	case errors.Is(err, ErrAgyNoRefreshToken):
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
	for _, sentinel := range []error{ErrAgyStateMismatch, ErrAgyCodeRejected, ErrAgyUnavailable, ErrAgyNoRefreshToken} {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	return fmt.Errorf("%w: %w", errAgyNetwork, err)
}

func (s *ConfigService) AgyLoginAvailable() bool {
	if s.OAuth == nil {
		return false
	}
	_, err := s.OAuth.Credentials()
	return err == nil
}

func (s *ConfigService) AgyStart() (string, error) {
	s.defaults()
	if s.OAuth == nil {
		return "", errAgyUnavailable
	}
	creds, err := s.OAuth.Credentials()
	if err != nil {
		return "", errAgyUnavailable
	}
	pending, err := NewAgyPending(s.Now(), agyLoginTTL)
	if err != nil {
		return "", fmt.Errorf("configops: start the antigravity sign-in: %w", err)
	}
	s.mu.Lock()
	s.pending = &pending
	s.mu.Unlock()
	return AgyAuthCodeURL(creds, pending), nil
}

func (s *ConfigService) AgyComplete(ctx context.Context, code string) (string, error) {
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
	normalized, err := AgyNormalizeCode(code, pending.State)
	if err != nil {
		s.clearAgyPending(pending.State, err)
		return "", err
	}
	exchange := s.exchange
	if exchange == nil {
		exchange = AgyExchange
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
	return AgyEmail(token.IDToken), nil
}

func (s *ConfigService) AgySaveToken(raw string) error {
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

func (s *ConfigService) AgyConnected() bool {
	if strings.TrimSpace(s.Home) == "" {
		return false
	}
	_, err := os.Stat(AgyTokenPath(s.Home))
	return err == nil
}

func (s *ConfigService) AgyIdentity() string {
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
	return AgyEmail(payload.IDToken)
}

func (s *ConfigService) AgyLogout() error {
	if strings.TrimSpace(s.Home) == "" {
		return nil
	}
	if err := os.Remove(AgyTokenPath(s.Home)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("configops: remove the antigravity token: %w", err)
	}
	return nil
}

func (s *ConfigService) agyPath() (string, error) {
	if strings.TrimSpace(s.Home) == "" {
		return "", errAgyUnavailable
	}
	return AgyTokenPath(s.Home), nil
}

func (s *ConfigService) agyPending() (AgyPending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		return AgyPending{}, false
	}
	if s.pending.Expired(s.Now()) {
		s.pending = nil
		return AgyPending{}, false
	}
	return *s.pending, true
}

func (s *ConfigService) clearAgyPending(state string, err error) {
	if err != nil && !errors.Is(err, ErrAgyCodeRejected) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil && s.pending.State == state {
		s.pending = nil
	}
}
