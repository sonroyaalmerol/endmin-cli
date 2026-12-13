package configops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type Model struct {
	ID          string
	Provider    string
	Name        string
	Description string
}

type catalogKeys struct {
	resolver llm.KeyResolver
	secrets  llm.SecretSource
}

func (c catalogKeys) APIKey(ctx context.Context, provider string) (string, error) {
	key, err := c.resolver.APIKey(ctx, provider)
	if err == nil && strings.TrimSpace(key) != "" {
		return key, nil
	}
	if c.secrets != nil {
		value, ok, secretErr := c.secrets.Secret(settings.ProviderSecretName(provider))
		if secretErr != nil {
			return "", secretErr
		}
		if ok && strings.TrimSpace(value) != "" {
			return value, nil
		}
	}
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("%w: %s", llm.ErrNoKey, provider)
}

func (s *Service) Catalog(ctx context.Context) ([]Model, error) {
	if s.Store == nil {
		return nil, fmt.Errorf("configops: the settings store is required")
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		return nil, err
	}
	keys := catalogKeys{
		resolver: llm.KeyResolver{Providers: cfg.Providers, AgentDir: s.AgentDir, Env: s.Getenv},
		secrets:  s.Store,
	}
	listings := inventory.NewProviderLister().Models(ctx, s.Doer, cfg, keys)
	out := make([]Model, 0, 16)
	failures := make([]error, 0, len(listings))
	for _, listing := range listings {
		if listing.Err != "" {
			failures = append(failures, fmt.Errorf("%s: %s", listing.Provider, listing.Err))
			continue
		}
		for _, id := range listing.Models {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			out = append(out, Model{ID: listing.Provider + "/" + id, Provider: listing.Provider})
		}
	}
	slices.SortFunc(out, func(a, b Model) int {
		if order := strings.Compare(a.Provider, b.Provider); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(out) == 0 && len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	return out, nil
}
