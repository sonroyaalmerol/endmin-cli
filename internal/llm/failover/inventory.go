package failover

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const listingLimit = 40

const (
	InventoryWorkerName  = "The workflow worker"
	InventoryAgyName     = "The agy CLI"
	InventoryNeitherName = "Neither inventory"
)

const (
	InventoryWorkerHint  = "add a provider to workflow-models.json and set <PROVIDER>_API_KEY or write agentDir/keys/<provider>"
	InventoryAgyHint     = "sign in to the agy CLI"
	InventoryNeitherHint = "configure a worker provider in workflow-models.json (<PROVIDER>_API_KEY or agentDir/keys/<provider>) or sign in to the agy CLI"
)

var (
	ErrModelNotListed = errors.New("is not an available model")
	ErrAmbiguous      = errors.New("matches several available models; name it as provider/id")
)

type ModelSet struct {
	Worker    []spec.Model
	WorkerErr error
	Agy       []spec.Model
	AgyErr    error
}

func NewModelSet(worker []spec.Model, workerErr error, agy []spec.Model, agyErr error) ModelSet {
	if workerErr != nil {
		worker = nil
	}
	if agyErr != nil {
		agy = nil
	}
	s := ModelSet{WorkerErr: workerErr, AgyErr: agyErr}
	for _, m := range worker {
		if m.Provider != "" && m.ID != "" {
			s.Worker = append(s.Worker, m)
		}
	}
	for _, m := range agy {
		if m.ID == "" {
			continue
		}
		m.Provider = spec.DriverProvider
		s.Agy = append(s.Agy, m)
	}
	return s
}

// Keys is every model the set can see, worker models first and then Antigravity
// models, in inventory order.
func (s ModelSet) Keys() []spec.Model {
	out := make([]spec.Model, 0, len(s.Worker)+len(s.Agy))
	if s.WorkerErr == nil {
		out = append(out, s.Worker...)
	}
	if s.AgyErr == nil {
		out = append(out, s.Agy...)
	}
	return out
}

func (s ModelSet) WorkerKeys() []string {
	return spec.Keys(s.Worker)
}

func (s ModelSet) AgyKeys() []string {
	return spec.Keys(s.Agy)
}

// KeysForProvider lists the canonical keys of every model one provider serves,
// in inventory order and without duplicates. Any provider works: api,
// antigravity and acp providers are grouped the same way, and a bare id is
// normalized to antigravity/<id> before it is compared.
func (s ModelSet) KeysForProvider(provider string) []string {
	name := strings.TrimSpace(provider)
	if name == "" {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, model := range s.Keys() {
		key := spec.NormalizeModelKey(model.Key())
		keyProvider, id, ok := strings.Cut(key, "/")
		if !ok || keyProvider != name || strings.TrimSpace(id) == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

// AllKeys lists every canonical model key in the set, in inventory order and
// without duplicates, so callers that only need the flat model list never need
// to know which inventory a model came from.
func (s ModelSet) AllKeys() []string {
	var out []string
	seen := make(map[string]bool)
	for _, model := range s.Keys() {
		key := spec.NormalizeModelKey(model.Key())
		if strings.TrimSpace(key) == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

func (s ModelSet) AgyIDs() []string {
	out := make([]string, 0, len(s.Agy))
	for _, m := range s.Agy {
		out = append(out, m.ID)
	}
	return out
}

func (s ModelSet) WorkerListed(key string) bool {
	return slices.Contains(s.WorkerKeys(), key)
}

func (s ModelSet) Resolve(requested string) (spec.Model, error) {
	requested = strings.TrimSpace(requested)
	provider, id, keyed := strings.Cut(requested, "/")
	var matches []spec.Model
	if !keyed {
		id = requested
	}
	for _, group := range [][]spec.Model{s.Worker, s.Agy} {
		for _, m := range group {
			if (!keyed || m.Provider == provider) && m.Matches(id) {
				// An effort variant keeps its id, so the effort it names
				// reaches the worker.
				m.ID = id
				matches = append(matches, m)
			}
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return spec.Model{}, fmt.Errorf("model %q %w. %s", requested, ErrModelNotListed, s.Listing())
	default:
		return spec.Model{}, fmt.Errorf("model %q %w: %s", requested, ErrAmbiguous, spec.JoinOr(spec.Keys(matches)))
	}
}

func (s ModelSet) Listing() string {
	parts := []string{
		s.group("Worker models", s.WorkerKeys(), s.WorkerErr, InventoryWorkerHint),
		s.group("Antigravity models", s.AgyIDs(), s.AgyErr, InventoryAgyHint),
	}
	return "Available: " + strings.Join(parts, "; ") + "."
}

func (s ModelSet) group(label string, keys []string, err error, hint string) string {
	switch {
	case err != nil:
		return fmt.Sprintf("%s: unavailable (%v)", label, err)
	case len(keys) == 0:
		return fmt.Sprintf("%s: none (%s)", label, hint)
	}
	if len(keys) > listingLimit {
		return fmt.Sprintf("%s %s and %d more", label, spec.JoinOr(keys[:listingLimit]), len(keys)-listingLimit)
	}
	return label + " " + spec.JoinOr(keys)
}

type MissingModels struct {
	Role      spec.Role
	Inventory string
	Stale     []string
	Err       error
	Hint      string
}

func (m MissingModels) Error() string {
	subject := m.Role + " models"
	switch {
	case len(m.Stale) > 0:
		msg := fmt.Sprintf("%s lists none of the configured %s (%s)", m.Inventory, subject, spec.JoinOr(m.Stale))
		if m.Err != nil {
			msg += "; " + m.Err.Error()
		}
		return msg + "; update workflow-models.json or make them available"
	case m.Err != nil:
		return fmt.Sprintf("%s could not list the %s: %v", m.Inventory, subject, m.Err)
	}
	return fmt.Sprintf("%s lists no %s; %s", m.Inventory, subject, m.Hint)
}

func NeitherSource(r spec.Role, agy, worker *MissingModels) *MissingModels {
	m := &MissingModels{Role: r, Inventory: InventoryNeitherName, Hint: InventoryNeitherHint}
	var unreadable, problems []string
	for _, inv := range []struct {
		name    string
		missing *MissingModels
	}{{InventoryAgyName, agy}, {InventoryWorkerName, worker}} {
		if inv.missing != nil {
			m.Stale = append(m.Stale, inv.missing.Stale...)
		}
		switch {
		case inv.missing == nil:
			continue
		case inv.missing.Err != nil:
			unreadable = append(unreadable, inv.name)
			problems = append(problems, fmt.Sprintf("%s: %v", inv.name, inv.missing.Err))
		default:
			problems = append(problems, inv.name+" lists none")
		}
	}
	if len(unreadable) > 0 {
		m.Err = errors.New(strings.Join(problems, "; "))
	}
	return m
}

func (s ModelSet) WorkerCandidates(r spec.Role, prefs []string) (keys []string, missing *MissingModels) {
	if s.WorkerErr != nil {
		return nil, &MissingModels{Role: r, Inventory: InventoryWorkerName, Err: s.WorkerErr}
	}
	keys, stale := spec.ApplyModelPrefs(prefs, s.WorkerKeys())
	if len(keys) == 0 {
		return nil, &MissingModels{Role: r, Inventory: InventoryWorkerName, Stale: stale, Hint: InventoryWorkerHint}
	}
	return keys, nil
}

func (s ModelSet) AgyCandidates(r spec.Role, prefs []string) (keys []string, missing *MissingModels) {
	if s.AgyErr != nil {
		return nil, &MissingModels{Role: r, Inventory: InventoryAgyName, Err: s.AgyErr}
	}
	ids, stale := spec.ApplyModelPrefs(prefs, s.AgyIDs())
	if len(ids) == 0 {
		return nil, &MissingModels{Role: r, Inventory: InventoryAgyName, Stale: stale, Hint: InventoryAgyHint}
	}
	for _, id := range ids {
		keys = append(keys, spec.AntigravityKey(id))
	}
	return keys, nil
}

func (s ModelSet) Candidates(r spec.Role, prefs []string) (keys []string, missing *MissingModels) {
	if !r.Spec().Antigravity {
		return s.WorkerCandidates(r, prefs)
	}
	if len(prefs) == 0 {
		agy, agyMissing := s.AgyCandidates(r, nil)
		worker, workerMissing := s.WorkerCandidates(r, nil)
		if len(agy) == 0 && len(worker) == 0 {
			return nil, NeitherSource(r, agyMissing, workerMissing)
		}
		return append(agy, worker...), nil
	}
	var listed []string
	if s.WorkerErr == nil {
		listed = append(listed, s.WorkerKeys()...)
	}
	if s.AgyErr == nil {
		listed = append(listed, s.AgyKeys()...)
	}
	keys, stale := spec.ApplyModelPrefs(prefs, listed)
	if len(keys) == 0 {
		var agyMissing, workerMissing *MissingModels
		if s.AgyErr != nil {
			agyMissing = &MissingModels{Err: s.AgyErr}
		}
		if s.WorkerErr != nil {
			workerMissing = &MissingModels{Err: s.WorkerErr}
		}
		missing = NeitherSource(r, agyMissing, workerMissing)
		missing.Stale = stale
		return nil, missing
	}
	return keys, nil
}

func (s ModelSet) Stale(prefs []string, bare bool) []string {
	var listed []string
	if bare {
		if s.AgyErr == nil {
			listed = s.AgyIDs()
		}
	} else {
		if s.WorkerErr == nil {
			listed = append(listed, s.WorkerKeys()...)
		}
		if s.AgyErr == nil {
			listed = append(listed, s.AgyKeys()...)
		}
	}
	_, stale := spec.ApplyModelPrefs(prefs, listed)
	return stale
}

func (s ModelSet) ProviderGap(provider string, chain []string) bool {
	name := strings.TrimSpace(provider)
	if name == "" || len(s.KeysForProvider(name)) == 0 {
		return false
	}
	return !slices.ContainsFunc(chain, func(key string) bool {
		keyProvider, _, ok := strings.Cut(spec.NormalizeModelKey(key), "/")
		return ok && keyProvider == name
	})
}

func (s ModelSet) ChainNotes(r spec.Role, prefs, chain, providers []string) []string {
	if len(prefs) == 0 {
		return nil
	}
	var stale []string
	for _, pref := range prefs {
		listed := s.WorkerKeys()
		if spec.IsAntigravity(pref) {
			listed = s.AgyKeys()
		}
		if !slices.ContainsFunc(listed, func(key string) bool {
			return spec.MatchKey(pref, key)
		}) {
			stale = append(stale, pref)
		}
	}
	var notes []string
	if len(stale) > 0 {
		list := strings.Join(stale[:min(3, len(stale))], ", ")
		if len(stale) > 3 {
			list += fmt.Sprintf(" (+%d more)", len(stale)-3)
		}
		notes = append(notes, "config: not in inventory (ignored): "+list)
	}
	for _, provider := range providers {
		if s.ProviderGap(provider, chain) {
			notes = append(notes, fmt.Sprintf("config: no %s models in %s chain", provider, r))
		}
	}
	return notes
}

func (s ModelSet) Unavailable() []string {
	var notes []string
	if s.WorkerErr != nil {
		notes = append(notes, InventoryWorkerName+" could not list its models: "+s.WorkerErr.Error())
	}
	if s.AgyErr != nil {
		notes = append(notes, InventoryAgyName+" could not list its models: "+s.AgyErr.Error())
	}
	return notes
}

const (
	settingsPath = "Settings"
)

var providerLabels = map[string]string{
	spec.ProviderAntigravity: "Antigravity",
	spec.ProviderOpenAI:      "OpenAI",
	spec.ProviderZAI:         "Z.ai",
	spec.ProviderOllamaCloud: "Ollama Cloud",
	spec.ProviderOpenCodeGo:  "OpenCode Go",
	spec.ProviderOpenRouter:  "OpenRouter",
	spec.ProviderDeepSeek:    "DeepSeek",
	spec.ProviderMoonshot:    "Moonshot",
	spec.ProviderCloudflare:  "Cloudflare",
	"moonshot-cn":            "Moonshot (China)",
	spec.ProviderAnthropic:   "Anthropic",
	spec.ProviderClaudeOAuth: "Claude OAuth",
	spec.ProviderGemini:      "Google Gemini",
	spec.ProviderXAI:         "xAI",
	spec.ProviderMistral:     "Mistral",
	spec.ProviderGroq:        "Groq",
	spec.ProviderCommandCode: "Command Code",
	"cerebras":               "Cerebras",
	"together":               "Together AI",
	"fireworks":              "Fireworks AI",
	"huggingface":            "Hugging Face",
	"nvidia":                 "NVIDIA",
	"baseten":                "Baseten",
	"vercel-ai-gateway":      "Vercel AI Gateway",
	"opencode":               "OpenCode Zen",
	"zai-coding":             "Z.ai Coding Plan",
	"zai-coding-cn":          "Zhipu Coding Plan (China)",
	"kimi-coding":            "Kimi for Coding",
	"kimi-coding-cn":         "Kimi for Coding (China)",
	"minimax":                "MiniMax",
	"minimax-cn":             "MiniMax (China)",
	"xiaomi":                 "Xiaomi MiMo",
	"xiaomi-token-plan-cn":   "Xiaomi Token Plan (China)",
	"xiaomi-token-plan-ams":  "Xiaomi Token Plan (Europe)",
	"xiaomi-token-plan-sgp":  "Xiaomi Token Plan (Singapore)",
	"qwen-token-plan":        "Qwen Token Plan",
	"qwen-token-plan-cn":     "Qwen Token Plan (China)",
	"ant-ling":               "Ant Ling",
}

func APIRunnable(ctx context.Context, cfg spec.ModelConfig, keys llm.KeySource) Runnable {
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
		if spec.IsPattern(key) {
			return false, "not an api model"
		}
		name := ProviderLabel(provider)
		providerConfig, ok := spec.LookupProvider(cfg.Providers, provider)
		if !ok {
			return false, fmt.Sprintf("unknown provider (%s → Providers → %s)", settingsPath, name)
		}
		// A provider is an API provider only when it declares the API transport;
		// acp and antigravity providers are rejected here without any key shape
		// heuristics.
		if providerConfig.TransportKind() != spec.ProviderKindAPI {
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
