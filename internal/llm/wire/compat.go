package wire

import (
	"net/url"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Compat is the resolved compatibility profile of one provider/model
// pair. It decides which wire dialect the request speaks and which of the
// provider's optional cache and usage knobs are safe to send, so a custom
// OpenAI-compatible proxy never receives a field it would reject.
type Compat struct {
	// AnthropicMessages selects the native /messages wire dialect.
	AnthropicMessages        bool
	AnthropicFirstParty      bool
	SupportsUsageInStreaming bool
	// SupportsAnthropicCache enables native Anthropic cache_control
	// breakpoints.
	SupportsAnthropicCache bool
	// SupportsCacheControl enables OpenRouter cache_control content parts,
	// which only Claude models accept.
	SupportsCacheControl bool
	// SupportsAutomaticCache enables OpenRouter's top-level cache_control,
	// which places the conversation-tail breakpoint on the last cacheable
	// block of every request.
	SupportsAutomaticCache       bool
	SupportsPromptCacheKey       bool
	SupportsPromptCacheRetention bool
	// SupportsReasoningEffort gates the reasoning_effort field: a provider
	// that does not document it rejects the request instead of ignoring it.
	SupportsReasoningEffort bool
	UseMaxCompletionTokens  bool
	OpenRouter              bool
	// SessionHeader names the header that carries the conversation, for
	// providers that route by it.
	SessionHeader string
	// ReturnsReasoning sends each assistant message's thinking back as
	// reasoning_content: DeepSeek's thinking mode refuses a request with tool
	// calls it cannot match to its own output (endmin mints tool-call ids)
	// unless it has them.
	ReturnsReasoning bool
}

// IsAnthropic reports whether the resolved profile speaks Anthropic's native
// /messages dialect.
func (c Compat) IsAnthropic() bool {
	return c.AnthropicMessages
}

func ResolveCompat(providerName string, provider spec.Provider, model string) Compat {
	name := strings.ToLower(strings.TrimSpace(providerName))
	host := BaseURLHost(provider.BaseURL)
	compat := Compat{SupportsUsageInStreaming: true}

	isCommandCode := name == spec.ProviderCommandCode || host == "api.commandcode.ai"
	if isCommandCode {
		compat.SessionHeader = "CommandCode-Session-Id"
	}

	anthropic := provider.API == spec.DialectAnthropicMessages ||
		(isCommandCode && isAnthropicModel(model)) ||
		(provider.API == "" && (name == "anthropic" || host == "api.anthropic.com"))
	if anthropic {
		compat.AnthropicMessages = true
		compat.AnthropicFirstParty = host == "api.anthropic.com"
		compat.SupportsAnthropicCache = true
		compat.SupportsUsageInStreaming = true
		applyCompatOverrides(&compat, provider.Compat)
		return compat
	}

	// A reasoning model takes max_completion_tokens wherever it is served:
	// an OpenAI-compatible proxy in front of an o-series model has the same
	// field name as OpenAI itself.
	compat.UseMaxCompletionTokens = isReasoningModel(model)
	switch {
	case name == spec.ProviderOpenRouter || host == "openrouter.ai":
		// OpenRouter only accepts cache_control content parts on Claude
		// models; other models reject the marked content parts.
		compat.OpenRouter = true
		compat.SupportsCacheControl = isAnthropicModel(model)
		compat.SupportsAutomaticCache = compat.SupportsCacheControl
		compat.SupportsReasoningEffort = true
	case name == spec.ProviderOpenCodeGo || host == "opencode.ai":
		compat.SessionHeader = "x-opencode-session"
	case name == spec.ProviderOpenAI || host == "api.openai.com":
		compat.SupportsPromptCacheKey = true
		compat.SupportsPromptCacheRetention = true
		compat.SupportsReasoningEffort = true
	case name == spec.ProviderDeepSeek || host == "api.deepseek.com":
		compat.ReturnsReasoning = true
	}
	applyCompatOverrides(&compat, provider.Compat)
	return compat
}

// applyCompatOverrides applies the explicit provider config last so an
// operator can opt in or out of any resolved default.
func applyCompatOverrides(compat *Compat, overrides *spec.ProviderCompat) {
	if overrides == nil {
		return
	}
	if overrides.SupportsUsageInStreaming != nil {
		compat.SupportsUsageInStreaming = *overrides.SupportsUsageInStreaming
	}
	if overrides.SupportsCacheControl != nil {
		compat.SupportsCacheControl = *overrides.SupportsCacheControl
		compat.SupportsAnthropicCache = *overrides.SupportsCacheControl
	}
	if overrides.SupportsPromptCacheKey != nil {
		compat.SupportsPromptCacheKey = *overrides.SupportsPromptCacheKey
	}
	if overrides.SupportsPromptCacheRetention != nil {
		compat.SupportsPromptCacheRetention = *overrides.SupportsPromptCacheRetention
	}
	if overrides.SupportsReasoningEffort != nil {
		compat.SupportsReasoningEffort = *overrides.SupportsReasoningEffort
	}
	if overrides.UseMaxCompletionTokens != nil {
		compat.UseMaxCompletionTokens = *overrides.UseMaxCompletionTokens
	}
}

func BaseURLHost(raw string) string {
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

// CacheRetention normalizes a requested retention. An empty value means the
// provider's default short-lived cache.
func CacheRetention(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "none":
		return "none"
	case "long":
		return "long"
	default:
		return "short"
	}
}
