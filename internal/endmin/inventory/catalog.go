package inventory

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	SourceWorker = "worker"
	SourceAgy    = "antigravity"

	settingsPath = "Settings"
)

var providerLabels = map[string]string{
	modelconfig.ProviderAntigravity: "Antigravity",
	modelconfig.ProviderOpenAI:      "OpenAI",
	modelconfig.ProviderZAI:         "Z.ai",
	modelconfig.ProviderOllamaCloud: "Ollama Cloud",
	modelconfig.ProviderOpenCodeGo:  "OpenCode Go",
	modelconfig.ProviderOpenRouter:  "OpenRouter",
	modelconfig.ProviderDeepSeek:    "DeepSeek",
	modelconfig.ProviderMoonshot:    "Moonshot",
	"anthropic":                     "Anthropic",
	"gemini":                        "Google Gemini",
}

type Entry struct {
	Key      string
	Provider string
	ID       string
	Label    string
	Source   string
	Runnable bool
	Reason   string
}

func Catalog(set Set, runnable failover.Runnable) []Entry {
	entries := make([]Entry, 0, len(set.Worker)+len(set.Agy))
	for _, group := range []struct {
		source string
		models []ports.Model
	}{
		{SourceWorker, set.Worker},
		{SourceAgy, set.Agy},
	} {
		entries = append(entries, catalogEntries(group.models, group.source, runnable)...)
	}
	return entries
}

// CatalogFromModels builds catalog entries from any canonical model list. It is
// the uniform path: api, antigravity and acp models are all just models, so the
// source of an entry is its provider rather than the transport that listed it.
func CatalogFromModels(models []ports.Model, runnable failover.Runnable) []Entry {
	return catalogEntries(models, "", runnable)
}

// catalogEntries renders one model list as catalog entries. A non-empty source
// overrides the per-model provider so legacy callers keep their grouping label.
func catalogEntries(models []ports.Model, source string, runnable failover.Runnable) []Entry {
	entries := make([]Entry, 0, len(models))
	for _, model := range models {
		if model.ID == "" {
			continue
		}
		key := model.Key()
		entry := Entry{Key: key, Provider: model.Provider, ID: model.ID, Source: model.Provider}
		if source != "" {
			entry.Source = source
		}
		entry.Label = strings.TrimSpace(model.Name)
		if entry.Label == "" {
			entry.Label = key
		}
		entry.Runnable = true
		if runnable != nil {
			entry.Runnable, entry.Reason = runnable(key)
		}
		entries = append(entries, entry)
	}
	return entries
}

func APIRunnable(ctx context.Context, cfg modelconfig.Config, keys llm.KeySource) failover.Runnable {
	resolver := keys
	if resolver == nil {
		resolver = llm.KeyResolver{Providers: cfg.Providers}
	}
	return func(model string) (bool, string) {
		key := strings.TrimSpace(model)
		provider, id, ok := strings.Cut(key, "/")
		if !ok || provider == "" || id == "" {
			return false, "not a provider/model key"
		}
		if modelconfig.IsPattern(key) {
			return false, "not an api model"
		}
		name := ProviderLabel(provider)
		providerConfig, ok := modelconfig.LookupProvider(cfg.Providers, provider)
		if !ok {
			return false, fmt.Sprintf("unknown provider (%s → Providers → %s)", settingsPath, name)
		}
		// A provider is an API provider only when it declares the API transport;
		// acp and antigravity providers are rejected here without any key shape
		// heuristics.
		if providerConfig.TransportKind() != modelconfig.ProviderKindAPI {
			return false, "not an api model"
		}
		if strings.TrimSpace(providerConfig.BaseURL) == "" {
			return false, fmt.Sprintf("no base URL (%s → Providers → %s)", settingsPath, name)
		}
		if cfg.Excluded(provider) {
			return false, fmt.Sprintf("provider excluded (%s → Providers → %s)", settingsPath, name)
		}
		if _, err := resolver.APIKey(ctx, provider); err != nil {
			if errors.Is(err, llm.ErrNoKey) {
				return false, fmt.Sprintf("no API key (%s → Providers → %s)", settingsPath, name)
			}
			return false, fmt.Sprintf("API key unavailable (%s → Providers → %s): %v", settingsPath, name, err)
		}
		return true, ""
	}
}

func ProviderLabel(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	if label, ok := providerLabels[trimmed]; ok {
		return label
	}
	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == '-' || r == '_' || r == ' '
	})
	for i, part := range parts {
		parts[i] = strings.ToUpper(part[:1]) + part[1:]
	}
	return strings.Join(parts, " ")
}
