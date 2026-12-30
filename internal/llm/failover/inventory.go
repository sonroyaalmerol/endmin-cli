package failover

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const listingLimit = 40

const (
	InventoryWorkerName = "The workflow worker"
	InventoryAgyName    = "The agy CLI"
)

const (
	InventoryWorkerHint = "add a provider to workflow-models.json and set <PROVIDER>_API_KEY or write agentDir/keys/<provider>"
	InventoryAgyHint    = "sign in to the agy CLI"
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

func (s ModelSet) AgyIDs() []string {
	out := make([]string, 0, len(s.Agy))
	for _, m := range s.Agy {
		out = append(out, m.ID)
	}
	return out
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

const ()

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
