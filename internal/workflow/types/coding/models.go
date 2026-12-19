package coding

import (
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"slices"
	"strings"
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
		return nil, errors.New(ErrNoWorkerModels + failover.InventoryWorkerHint)
	}
	return models, nil
}

func preferred(keys ...string) string {
	if len(keys) == 0 {
		return ""
	}
	return " (preferred: " + spec.JoinOr(keys) + ")"
}

func scoutLead(scouts []string) string {
	if len(scouts) == 0 {
		return "the first configured worker model with quota"
	}
	return scouts[0] + " first, then the other preferred scouts"
}

func reviewLead(antigravity, reviewers []string) string {
	if len(antigravity) == 0 && len(reviewers) == 0 {
		return "the first model the agy CLI lists"
	}
	return "the first listed review preference " + reviewPrefs(antigravity, reviewers)
}

func reviewPrefs(antigravity, reviewers []string) string {
	var parts []string
	if len(antigravity) > 0 {
		parts = append(parts, "Antigravity "+spec.JoinOr(antigravity))
	}
	if len(reviewers) > 0 {
		parts = append(parts, "reviewer "+spec.JoinOr(reviewers))
	}
	return "(" + strings.Join(parts, "; ") + ")"
}

func scoutChoices(scouts []string) string {
	if len(scouts) == 0 {
		return "any configured worker model (provider/id)"
	}
	return spec.JoinOr(scouts)
}

func reviewChoices(antigravity, reviewers []string) string {
	var parts []string
	if len(antigravity) > 0 {
		parts = append(parts, "Antigravity "+spec.JoinOr(antigravity))
	} else {
		parts = append(parts, "an Antigravity model id (agy models)")
	}
	if len(reviewers) > 0 {
		parts = append(parts, "the reviewer "+spec.JoinOr(reviewers))
	} else {
		parts = append(parts, "any configured worker model (provider/id)")
	}
	return strings.Join(parts, " or ")
}

// isAPIModel reports whether key addresses a model served by an "api" kind
// provider. Model keys are canonical ("<provider>/<id>"), so the provider is
// resolved from the configuration rather than guessed from the key shape.
func isAPIModel(cfg spec.ModelConfig, key string) bool {
	norm := spec.NormalizeModelKey(key)
	provider, _, ok := strings.Cut(norm, "/")
	if !ok {
		return false
	}
	p, ok := spec.LookupProvider(cfg.Providers, provider)
	if !ok {
		// Unconfigured providers fall back to the default "api" kind so that
		// legacy configurations keep treating their model keys as API models.
		return true
	}
	return p.TransportKind() == spec.ProviderKindAPI
}

func reviewerChains(cfg spec.ModelConfig) (agyIDs, reviewerKeys []string) {
	agyIDs = cfg.AntigravityIDs(spec.Reviewer)
	for _, key := range cfg.Chain(spec.Reviewer) {
		if !isAPIModel(cfg, key) || spec.IsPattern(key) {
			continue
		}
		reviewerKeys = append(reviewerKeys, key)
	}
	return agyIDs, reviewerKeys
}

func DiscoverWorkerDescription(cfg spec.ModelConfig) string {
	agyIDs, reviewers := reviewerChains(cfg)
	return fmt.Sprintf(ToolDiscoverWorkerDescriptionFmt, scoutLead(cfg.Chain(spec.Scout)), reviewLead(agyIDs, reviewers))
}

func DiscoverModelParamDesc(cfg spec.ModelConfig) string {
	agyIDs, reviewers := reviewerChains(cfg)
	return fmt.Sprintf(ParamDiscoverModelDescFmt, preferred(cfg.Chain(spec.Scout)...), reviewLead(agyIDs, reviewers))
}

func DiscoverModelChoiceText(cfg spec.ModelConfig) string {
	agyIDs, reviewers := reviewerChains(cfg)
	return fmt.Sprintf(ErrDiscoverModelChoiceFmt, scoutChoices(cfg.Chain(spec.Scout)), reviewChoices(agyIDs, reviewers))
}

func ReviewerWorkerName(key string) string {
	_, id, _ := strings.Cut(key, "/")
	return fmt.Sprintf(ReviewerWorkerFmt, id)
}

func isReviewer(cfg spec.ModelConfig, key string) bool {
	return slices.Contains(cfg.Chain(spec.Reviewer), key)
}

func researchModel(cfg spec.ModelConfig, key string) bool {
	return key != "" && isAPIModel(cfg, key) && !isReviewer(cfg, key)
}
