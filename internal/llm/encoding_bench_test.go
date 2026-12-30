package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

func BenchmarkReasoningEncoding(b *testing.B) {
	req := ChatRequest{Model: "deepseek-v4.1-flash"}
	for i := 0; i < 40; i++ {
		req.Messages = append(req.Messages, Message{Role: "assistant", Content: "ok", Reasoning: strings.Repeat("this describes a solution to the user's question. ", 80)}, Message{Role: "tool", Content: strings.Repeat("results ", 300)})
	}
	for b.Loop() {
		wire := wireRequestFrom(req, providerCompat{ReturnsReasoning: true})
		if _, err := encodeRequest(wire, req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAnthropicEncoding(b *testing.B) {
	req := ChatRequest{
		Provider: "anthropic",
		Model:    "claude-sonnet-4-5",
		Messages: []Message{
			{Role: "system", Content: strings.Repeat("these are the system instructions. ", 120)},
			{Role: "user", Content: strings.Repeat("this is the question. ", 60)},
		},
		Tools:          []ToolSpec{{Name: "read_file", Description: prompt.Content("Read a file"), Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)}},
		ResponseFormat: &ResponseFormat{Type: "json_schema", Name: "answer", Schema: json.RawMessage(`{"type":"object","properties":{"choice":{"type":"integer"},"reason":{"type":"string"}}}`), Strict: true},
		MaxTokens:      1024,
		CacheRetention: "long",
	}
	compat := resolveCompat("anthropic", spec.Provider{BaseURL: "https://api.anthropic.com/v1", API: spec.DialectAnthropicMessages}, req.Model)
	for b.Loop() {
		out, err := anthropicRequestFrom(req, compat, false, "")
		must.OK(b, err)
		if _, err := encodeRequest(out, req); err != nil {
			b.Fatal(err)
		}
	}
}
