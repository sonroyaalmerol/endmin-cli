package llm

import (
	"net/url"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

// providerCompat is the resolved compatibility profile of one provider/model
// pair. It decides which wire dialect the request speaks and which of the
// provider's optional cache and usage knobs are safe to send, so a custom
// OpenAI-compatible proxy never receives a field it would reject.
type providerCompat struct {
	// anthropicMessages selects the native /messages wire dialect.
	anthropicMessages        bool
	supportsUsageInStreaming bool
	// supportsAnthropicCache enables native Anthropic cache_control
	// breakpoints.
	supportsAnthropicCache bool
	// supportsCacheControl enables OpenRouter cache_control content parts,
	// which only Claude models accept.
	supportsCacheControl         bool
	supportsPromptCacheKey       bool
	supportsPromptCacheRetention bool
	// supportsReasoningEffort gates the reasoning_effort field: a provider
	// that does not document it rejects the request instead of ignoring it.
	supportsReasoningEffort bool
	useMaxCompletionTokens  bool
}

// isAnthropic reports whether the resolved profile speaks Anthropic's native
// /messages dialect.
func (c providerCompat) isAnthropic() bool {
	return c.anthropicMessages
}

func resolveCompat(providerName string, provider modelconfig.Provider, model string) providerCompat {
	name := strings.ToLower(strings.TrimSpace(providerName))
	host := baseURLHost(provider.BaseURL)
	compat := providerCompat{supportsUsageInStreaming: true}

	anthropic := provider.API == modelconfig.DialectAnthropicMessages ||
		(provider.API == "" && (name == "anthropic" || host == "api.anthropic.com"))
	if anthropic {
		compat.anthropicMessages = true
		compat.supportsAnthropicCache = true
		compat.supportsUsageInStreaming = true
		applyCompatOverrides(&compat, provider.Compat)
		return compat
	}

	// A reasoning model takes max_completion_tokens wherever it is served:
	// an OpenAI-compatible proxy in front of an o-series model has the same
	// field name as OpenAI itself.
	compat.useMaxCompletionTokens = isReasoningModel(model)
	switch {
	case name == modelconfig.ProviderOpenRouter || host == "openrouter.ai":
		// OpenRouter only accepts cache_control content parts on Claude
		// models; other models reject the marked content parts.
		compat.supportsCacheControl = isAnthropicModel(model)
		compat.supportsReasoningEffort = true
	case name == modelconfig.ProviderOpenAI || host == "api.openai.com":
		compat.supportsPromptCacheKey = true
		compat.supportsPromptCacheRetention = true
		compat.supportsReasoningEffort = true
	}
	applyCompatOverrides(&compat, provider.Compat)
	return compat
}

// applyCompatOverrides applies the explicit provider config last so an
// operator can opt in or out of any resolved default.
func applyCompatOverrides(compat *providerCompat, overrides *modelconfig.ProviderCompat) {
	if overrides == nil {
		return
	}
	if overrides.SupportsUsageInStreaming != nil {
		compat.supportsUsageInStreaming = *overrides.SupportsUsageInStreaming
	}
	if overrides.SupportsCacheControl != nil {
		compat.supportsCacheControl = *overrides.SupportsCacheControl
		compat.supportsAnthropicCache = *overrides.SupportsCacheControl
	}
	if overrides.SupportsPromptCacheKey != nil {
		compat.supportsPromptCacheKey = *overrides.SupportsPromptCacheKey
	}
	if overrides.SupportsPromptCacheRetention != nil {
		compat.supportsPromptCacheRetention = *overrides.SupportsPromptCacheRetention
	}
	if overrides.SupportsReasoningEffort != nil {
		compat.supportsReasoningEffort = *overrides.SupportsReasoningEffort
	}
	if overrides.UseMaxCompletionTokens != nil {
		compat.useMaxCompletionTokens = *overrides.UseMaxCompletionTokens
	}
}

func baseURLHost(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

// isAnthropicModel matches the Claude model ids an OpenRouter cache_control
// part is valid for.
func isAnthropicModel(model string) bool {
	id := strings.ToLower(strings.TrimSpace(model))
	if id == "" {
		return false
	}
	if strings.HasPrefix(id, "anthropic/") || strings.HasPrefix(id, "claude") {
		return true
	}
	if _, tail, ok := strings.Cut(id, "/"); ok {
		return strings.HasPrefix(tail, "claude")
	}
	return false
}

// isReasoningModel matches the OpenAI reasoning families that take
// max_completion_tokens instead of max_tokens.
func isReasoningModel(model string) bool {
	id := strings.ToLower(strings.TrimSpace(model))
	if _, tail, ok := strings.Cut(id, "/"); ok {
		id = tail
	}
	for _, prefix := range []string{"o1", "o3", "o4", "gpt-5"} {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return false
}

// cacheRetention normalizes a requested retention. An empty value means the
// provider's default short-lived cache.
func cacheRetention(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "none":
		return "none"
	case "long":
		return "long"
	default:
		return "short"
	}
}
