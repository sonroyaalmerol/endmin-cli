package llm

import (
	"encoding/json"
	"strings"
)

// Usage is the normalized token accounting of one completion. CacheReadTokens
// are prompt tokens the provider served from its prompt cache; they are part
// of PromptTokens for every provider that reports them. ReasoningTokens is the
// share of CompletionTokens the model spent thinking, reported separately so a
// cheap reply that thought hard is still accounted for.
type Usage struct {
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
}

// usageFields covers every provider spelling of the usage object. The OpenAI
// family nests cache reads under prompt_tokens_details, DeepSeek puts them at
// the top level, and Anthropic names them cache_*_input_tokens.
type usageFields struct {
	PromptTokens             int64 `json:"prompt_tokens"`
	CompletionTokens         int64 `json:"completion_tokens"`
	TotalTokens              int64 `json:"total_tokens"`
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	ReasoningTokens          int64 `json:"reasoning_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	PromptCacheHitTokens     int64 `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens    int64 `json:"prompt_cache_miss_tokens"`
	CacheWriteTokens         int64 `json:"cache_write_tokens"`
	PromptTokensDetails      *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// ParseUsage normalizes a provider usage object. It reports false for an
// absent or empty payload so callers can skip a usage update.
func ParseUsage(raw json.RawMessage) (Usage, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return Usage{}, false
	}
	var fields usageFields
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Usage{}, false
	}
	usage := Usage{
		PromptTokens:     fields.PromptTokens,
		CompletionTokens: fields.CompletionTokens,
		TotalTokens:      fields.TotalTokens,
		CacheWriteTokens: fields.CacheCreationInputTokens,
		ReasoningTokens:  fields.ReasoningTokens,
	}
	if usage.CacheWriteTokens == 0 {
		// OpenRouter and a few OpenAI-compatible proxies report the stored
		// prefix as cache_write_tokens rather than Anthropic's spelling.
		usage.CacheWriteTokens = fields.CacheWriteTokens
	}
	if usage.ReasoningTokens == 0 && fields.CompletionTokensDetails != nil {
		usage.ReasoningTokens = fields.CompletionTokensDetails.ReasoningTokens
	}
	usage.CacheReadTokens = fields.CacheReadInputTokens
	if usage.CacheReadTokens == 0 {
		usage.CacheReadTokens = fields.PromptCacheHitTokens
	}
	if usage.CacheReadTokens == 0 && fields.PromptTokensDetails != nil {
		usage.CacheReadTokens = fields.PromptTokensDetails.CachedTokens
	}
	// Anthropic reports the uncached input, the cache read and the cache
	// write separately, so the prompt size is their sum. DeepSeek's
	// prompt_cache_miss_tokens is deliberately ignored: a miss is not a
	// cache write.
	if fields.PromptTokens == 0 && (fields.InputTokens != 0 || usage.CacheReadTokens != 0 || usage.CacheWriteTokens != 0) {
		usage.PromptTokens = fields.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
	}
	// output_tokens is the only completion count Anthropic and some proxies
	// report; map it whenever the OpenAI field is absent, whether or not a
	// prompt count came along with it.
	if usage.CompletionTokens == 0 {
		usage.CompletionTokens = fields.OutputTokens
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	if usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.TotalTokens == 0 {
		return Usage{}, false
	}
	return usage, true
}
