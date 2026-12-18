package settings

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// KeyRefused is a provider that turned a key down.
type KeyRefused struct{ Provider string }

func (e *KeyRefused) Error() string { return e.Provider + " does not accept the key" }

// keyChecks are where a provider tells a good key from a bad one, when its
// list of models is open to all.
var keyChecks = map[string]string{spec.ProviderOpenRouter: "/key"}

// TryProvider asks an API provider something only a good key gets an answer
// to. It returns a KeyRefused when the key is bad, and other errors when that
// could not be told.
func (s *ConfigService) TryProvider(ctx context.Context, name string) error {
	if s.Store == nil {
		return errors.New("configops: the settings store is required")
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		return err
	}
	provider, ok := spec.LookupProvider(cfg.Providers, name)
	if !ok || provider.BaseURL == "" {
		return fmt.Errorf("configops: %s has no address to ask", name)
	}
	key, ok, err := s.Store.Secret(ProviderSecretName(name))
	if err != nil || !ok {
		return errors.Join(err, fmt.Errorf("configops: %s has no key", name))
	}
	path := keyChecks[name]
	if path == "" {
		path = "/models"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(provider.BaseURL, "/")+path, nil)
	if err != nil {
		return err
	}
	if provider.API == spec.DialectAnthropicMessages && anthropic.IsOAuthToken(key) {
		anthropic.ApplyOAuthHeaders(req.Header, key, anthropic.ClaudeCodeVersion(), false)
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := s.Doer.Do(req)
	if err != nil {
		return err
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return &KeyRefused{Provider: name}
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("configops: %s answered %s", name, resp.Status)
	}
	return nil
}
