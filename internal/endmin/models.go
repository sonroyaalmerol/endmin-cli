package endmin

import (
	"context"
	"errors"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func WorkerModels(ctx context.Context, cfg spec.ModelConfig, agentDir string, secrets llm.SecretSource) ([]spec.Model, error) {
	return workerModelsFor(ctx, cfg, newRegistry(cfg, agentDir, secrets))
}

func newRegistry(cfg spec.ModelConfig, agentDir string, secrets llm.SecretSource) *agent.BackendRegistry {
	return agent.NewBackendRegistry(agent.BackendDeps{Config: cfg, AgentDir: agentDir, Secrets: secrets})
}

func workerModelsFor(ctx context.Context, cfg spec.ModelConfig, reg *agent.BackendRegistry) ([]spec.Model, error) {
	runnable := reg.Runnable(ctx)
	var keys []string
	for _, r := range spec.AllRoles {
		keys = append(keys, cfg.Chain(r)...)
	}
	seen := make(map[string]bool, len(keys))
	models := make([]spec.Model, 0, len(keys))
	for _, key := range keys {
		provider, id, paired := strings.Cut(key, "/")
		if !paired || provider == "" || id == "" || seen[key] || spec.IsPattern(key) {
			continue
		}
		if ok, _ := runnable(key); !ok {
			continue
		}
		b, _, err := reg.Resolve(key)
		if err != nil || b.Kind() != agent.KindAPI {
			continue
		}
		seen[key] = true
		models = append(models, spec.Model{Provider: provider, ID: id})
	}
	if len(models) == 0 {
		return nil, errors.New(ErrNoWorkerModels + llm.InventoryWorkerHint)
	}
	return models, nil
}
