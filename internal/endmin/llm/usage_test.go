package llm_test

import (
	"encoding/json"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
)

func TestParseUsage(t *testing.T) {
	t.Run("openai cached tokens detail", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{
			"prompt_tokens": 1200,
			"completion_tokens": 80,
			"total_tokens": 1280,
			"prompt_tokens_details": {"cached_tokens": 1024}
		}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		want := llm.Usage{PromptTokens: 1200, CompletionTokens: 80, TotalTokens: 1280, CacheReadTokens: 1024}
		if usage != want {
			t.Fatalf("usage = %+v, want %+v", usage, want)
		}
	})

	t.Run("openrouter and gemini and groq share the openai shape", func(t *testing.T) {
		for name, raw := range map[string]string{
			"openrouter": `{"prompt_tokens":300,"completion_tokens":30,"total_tokens":330,"prompt_tokens_details":{"cached_tokens":256}}`,
			"gemini":     `{"prompt_tokens":300,"completion_tokens":30,"total_tokens":330,"prompt_tokens_details":{"cached_tokens":256}}`,
			"groq":       `{"prompt_tokens":300,"completion_tokens":30,"total_tokens":330,"prompt_tokens_details":{"cached_tokens":256}}`,
		} {
			usage, ok := llm.ParseUsage(json.RawMessage(raw))
			if !ok {
				t.Fatalf("%s: ParseUsage reported an empty usage", name)
			}
			if usage.PromptTokens != 300 || usage.CacheReadTokens != 256 {
				t.Fatalf("%s: usage = %+v, want 300 prompt with 256 cache reads", name, usage)
			}
		}
	})

	t.Run("deepseek cache hit tokens", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{
			"prompt_tokens": 900,
			"completion_tokens": 60,
			"total_tokens": 960,
			"prompt_cache_hit_tokens": 640,
			"prompt_cache_miss_tokens": 260
		}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		if usage.CacheReadTokens != 640 {
			t.Fatalf("CacheReadTokens = %d, want 640", usage.CacheReadTokens)
		}
		if usage.CacheWriteTokens != 0 {
			t.Fatalf("CacheWriteTokens = %d, want a miss to stay a miss", usage.CacheWriteTokens)
		}
		if usage.PromptTokens != 900 || usage.CompletionTokens != 60 {
			t.Fatalf("usage = %+v, want the reported prompt and completion counts", usage)
		}
	})

	t.Run("anthropic input and cache split sums into the prompt", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{
			"input_tokens": 100,
			"output_tokens": 40,
			"cache_read_input_tokens": 2000,
			"cache_creation_input_tokens": 300
		}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		want := llm.Usage{PromptTokens: 2400, CompletionTokens: 40, TotalTokens: 2440, CacheReadTokens: 2000, CacheWriteTokens: 300}
		if usage != want {
			t.Fatalf("usage = %+v, want %+v", usage, want)
		}
	})

	t.Run("anthropic without cache counts", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{"input_tokens":70,"output_tokens":7}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		want := llm.Usage{PromptTokens: 70, CompletionTokens: 7, TotalTokens: 77}
		if usage != want {
			t.Fatalf("usage = %+v, want %+v", usage, want)
		}
	})

	t.Run("zero cache counts are not reported as cache reads", func(t *testing.T) {
		usage, ok := llm.ParseUsage(json.RawMessage(`{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":0}}`))
		if !ok {
			t.Fatal("ParseUsage reported an empty usage")
		}
		if usage.CacheReadTokens != 0 || usage.CacheWriteTokens != 0 {
			t.Fatalf("usage = %+v, want no cache traffic", usage)
		}
	})

	t.Run("empty and malformed payloads report nothing", func(t *testing.T) {
		for name, raw := range map[string]string{
			"empty":     "",
			"spaces":    "   ",
			"null":      "null",
			"spaced":    " null ",
			"malformed": `{"prompt_tokens":`,
			"array":     `[1,2,3]`,
			"zeros":     `{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`,
		} {
			if usage, ok := llm.ParseUsage(json.RawMessage(raw)); ok || usage != (llm.Usage{}) {
				t.Fatalf("%s: ParseUsage(%q) = %+v, %v; want a zero usage and false", name, raw, usage, ok)
			}
		}
	})
}
