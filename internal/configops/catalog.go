package configops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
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

// Catalog lists every model this installation can use, whichever transport
// serves it. API providers keep their live HTTP listing because it is the only
// path that reports per-provider failures to the caller; antigravity and acp
// providers are listed through the same backend registry a run resolves models
// against, so the catalog and the run never disagree about what exists. The
// run policy is applied here exactly as it is applied at run time: a disabled or
// unlisted provider contributes no models at all.
func (s *Service) Catalog(ctx context.Context) ([]Model, error) {
	if s.Store == nil {
		return nil, fmt.Errorf("configops: the settings store is required")
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		return nil, err
	}
	out := make([]Model, 0, 16)
	failures := make([]error, 0, 8)
	s.appendAPIModels(ctx, cfg, &out, &failures)
	s.appendBackendModels(ctx, cfg, &out, &failures)

	out = dedupeModels(out)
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

// appendAPIModels lists the configured API providers through the live lister.
// Unconfigured providers stay silent and provider failures are reported, which
// is what an operator sees when a key or an endpoint is wrong.
func (s *Service) appendAPIModels(ctx context.Context, cfg modelconfig.Config, out *[]Model, failures *[]error) {
	keys := catalogKeys{
		resolver: llm.KeyResolver{Providers: cfg.Providers, AgentDir: s.AgentDir, Env: s.Getenv},
		secrets:  s.Store,
	}
	listings := inventory.NewProviderLister().Models(ctx, s.Doer, cfg, keys)
	for _, listing := range listings {
		if !s.allowedAPIProvider(cfg, listing.Provider) {
			continue
		}
		if listing.Err != "" {
			*failures = append(*failures, fmt.Errorf("%s: %s", listing.Provider, listing.Err))
			continue
		}
		for _, id := range listing.Models {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			*out = append(*out, Model{ID: listing.Provider + "/" + id, Provider: listing.Provider})
		}
	}
}

// appendBackendModels lists the agent-backed providers (antigravity and acp)
// through the backend registry, which is the same table a run resolves model
// keys against. Only configured, allowed, non-excluded providers whose command
// exists are asked: a provider that was never declared, that the policy hides,
// or whose agent is not installed contributes nothing instead of failing the
// whole catalog. An agent that is installed but errors while listing is
// reported as a provider failure, like an API provider with a bad endpoint.
func (s *Service) appendBackendModels(ctx context.Context, cfg modelconfig.Config, out *[]Model, failures *[]error) {
	reg := backend.NewRegistry(backend.Deps{
		Config:     cfg,
		Policy:     s.Policy,
		AgentDir:   s.AgentDir,
		Secrets:    s.Store,
		Doer:       s.Doer,
		LookPath:   s.LookPath,
		AgyCatalog: s.AgyCatalog,
	})
	for _, b := range reg.Backends() {
		kind := b.Kind()
		if kind != backend.KindAntigravity && kind != backend.KindACP {
			continue
		}
		name := b.Name()
		if !s.agentConfigured(cfg, name, kind) {
			continue
		}
		if cfg.Excluded(name) {
			continue
		}
		if ok, _ := s.Policy.IsAllowed(name, kind); !ok {
			continue
		}
		if !s.providerCommandAvailable(cfg, name) {
			continue
		}
		models, err := b.Models(ctx)
		if err != nil {
			*failures = append(*failures, fmt.Errorf("%s: %w", name, err))
			continue
		}
		for _, model := range models {
			key := strings.TrimSpace(model.Key())
			if key == "" {
				continue
			}
			*out = append(*out, Model{ID: key, Provider: model.Provider, Name: model.Name})
		}
	}
}

// allowedAPIProvider reports whether an API provider may be listed. The kind is
// taken from the merged definition so an explicit "kind": "api" and an unset
// kind are treated identically.
func (s *Service) allowedAPIProvider(cfg modelconfig.Config, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || cfg.Excluded(name) {
		return false
	}
	if provider, ok := modelconfig.LookupProvider(cfg.Providers, name); ok {
		if provider.TransportKind() != modelconfig.ProviderKindAPI {
			return false
		}
	}
	ok, _ := s.Policy.IsAllowed(name, backend.KindAPI)
	return ok
}

// agentConfigured reports whether an agent-backed provider is part of this
// installation's configuration. A built-in agent whose binary happens to exist
// is not listed just because it exists: like an API provider without an
// endpoint, a provider the configuration never declares contributes nothing, so
// the catalog reports what was set up rather than everything on the PATH.
func (s *Service) agentConfigured(cfg modelconfig.Config, name string, kind backend.Kind) bool {
	if kind != backend.KindAntigravity && kind != backend.KindACP {
		return false
	}
	_, declared := cfg.Providers[name]
	return declared
}

// providerCommandAvailable reports whether the executable an agent-backed
// provider runs can be found. Providers without a command are never listed: an
// acp provider without a command cannot start anything.
func (s *Service) providerCommandAvailable(cfg modelconfig.Config, name string) bool {
	provider, ok := modelconfig.LookupProvider(cfg.Providers, name)
	if !ok {
		return false
	}
	command := strings.TrimSpace(provider.Command)
	if command == "" {
		return false
	}
	if s.LookPath == nil {
		return true
	}
	_, err := s.LookPath(command)
	return err == nil
}

// dedupeModels drops repeated model keys while keeping the first record, so a
// provider listed by two sources appears once.
func dedupeModels(models []Model) []Model {
	seen := make(map[string]bool, len(models))
	out := make([]Model, 0, len(models))
	for _, model := range models {
		id := strings.TrimSpace(model.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		model.ID = id
		out = append(out, model)
	}
	return out
}
