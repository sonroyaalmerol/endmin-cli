package worker

import (
	"context"
	"errors"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func WorkerModels(ctx context.Context, cfg modelconfig.Config, agentDir string) ([]ports.Model, error) {
	return workerModelsFor(ctx, cfg, agentDir, nil)
}

func workerModelsFor(ctx context.Context, cfg modelconfig.Config, agentDir string, secrets llm.SecretSource) ([]ports.Model, error) {
	resolver := llm.KeyResolver{Providers: cfg.Providers, AgentDir: agentDir, Secrets: secrets}
	var keys []string
	for _, r := range role.All {
		keys = append(keys, cfg.Chain(r)...)
	}
	keys = append(keys, cfg.RouterConfig().WorkerCandidates...)
	if decider := strings.TrimSpace(cfg.RouterConfig().Decider); decider != "" {
		keys = append(keys, decider)
	}
	seen := make(map[string]bool, len(keys))
	models := make([]ports.Model, 0, len(keys))
	for _, key := range keys {
		provider, id, paired := strings.Cut(key, "/")
		if !paired || provider == "" || id == "" || seen[key] || modelconfig.IsPattern(key) || modelconfig.IsAntigravity(key) || cfg.Excluded(provider) {
			continue
		}
		seen[key] = true
		providerConfig, ok := modelconfig.LookupProvider(cfg.Providers, provider)
		if !ok || strings.TrimSpace(providerConfig.BaseURL) == "" {
			continue
		}
		if _, err := resolver.APIKey(ctx, provider); err != nil {
			continue
		}
		models = append(models, ports.Model{Provider: provider, ID: id})
	}
	if len(models) == 0 {
		return nil, errors.New(ErrNoWorkerModels + inventory.WorkerHint)
	}
	return models, nil
}
