package worker

import (
	"context"
	"errors"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func WorkerModels(ctx context.Context, cfg modelconfig.Config, agentDir string, secrets llm.SecretSource) ([]ports.Model, error) {
	return workerModelsFor(ctx, cfg, newRegistry(cfg, agentDir, secrets))
}

// WorkerModelsWithRegistry lists every runnable model across all backends
// (api, antigravity and acp) using a pre-built registry.
func WorkerModelsWithRegistry(ctx context.Context, reg *backend.Registry) ([]ports.Model, error) {
	if reg == nil {
		return nil, errors.New(ErrNoWorkerModels + inventory.WorkerHint)
	}
	models, err := reg.Models(ctx)
	if err != nil {
		return nil, err
	}
	if len(models) == 0 {
		return nil, errors.New(ErrNoWorkerModels + inventory.WorkerHint)
	}
	return models, nil
}

func newRegistry(cfg modelconfig.Config, agentDir string, secrets llm.SecretSource) *backend.Registry {
	return backend.NewRegistry(backend.Deps{Config: cfg, AgentDir: agentDir, Secrets: secrets})
}

func workerModelsFor(ctx context.Context, cfg modelconfig.Config, reg *backend.Registry) ([]ports.Model, error) {
	runnable := reg.Runnable(ctx)
	var keys []string
	for _, r := range role.All {
		keys = append(keys, cfg.Chain(r)...)
	}
	seen := make(map[string]bool, len(keys))
	models := make([]ports.Model, 0, len(keys))
	for _, key := range keys {
		provider, id, paired := strings.Cut(key, "/")
		if !paired || provider == "" || id == "" || seen[key] || modelconfig.IsPattern(key) {
			continue
		}
		if ok, _ := runnable(key); !ok {
			continue
		}
		b, _, err := reg.Resolve(key)
		if err != nil || b.Kind() != backend.KindAPI {
			continue
		}
		seen[key] = true
		models = append(models, ports.Model{Provider: provider, ID: id})
	}
	if len(models) == 0 {
		return nil, errors.New(ErrNoWorkerModels + inventory.WorkerHint)
	}
	return models, nil
}
