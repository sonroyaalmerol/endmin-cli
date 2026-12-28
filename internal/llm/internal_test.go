package llm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestAnthropicImagesGoInTheirBlocks(t *testing.T) {
	img := Image{MediaType: "image/png", Data: []byte("png")}
	req, err := anthropicRequestFrom(ChatRequest{Model: "m", Messages: []Message{
		{Role: "user", Content: "look", Images: []Image{img}},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "a", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "a", Content: "the image:", Images: []Image{img}},
	}}, providerCompat{}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(req.Messages)
	if err != nil {
		t.Fatal(err)
	}
	wire := string(raw)
	if strings.Count(wire, `"type":"image"`) != 2 || !strings.Contains(wire, `"media_type":"image/png"`) || !strings.Contains(wire, `"type":"tool_result"`) {
		t.Fatalf("anthropic messages = %s", wire)
	}
}

func TestAnthropicStreamAsksForTheModelCeiling(t *testing.T) {
	msgs := []Message{{Role: "user", Content: "hi"}}
	streamed, err := anthropicRequestFrom(ChatRequest{Provider: "claude-oauth", Model: "claude-opus-5-5", Messages: msgs}, providerCompat{}, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if streamed.MaxTokens != 128000 {
		t.Fatalf("streamed max_tokens = %d, want the model's 128000", streamed.MaxTokens)
	}
	whole, err := anthropicRequestFrom(ChatRequest{Provider: "claude-oauth", Model: "claude-opus-5-5", Messages: msgs}, providerCompat{}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if whole.MaxTokens != defaultAnthropicMaxTokens {
		t.Fatalf("unstreamed max_tokens = %d, want %d", whole.MaxTokens, defaultAnthropicMaxTokens)
	}
	set, err := anthropicRequestFrom(ChatRequest{Provider: "claude-oauth", Model: "claude-opus-5-5", Messages: msgs, MaxTokens: 500}, providerCompat{}, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if set.MaxTokens != 500 {
		t.Fatalf("explicit max_tokens = %d, want 500", set.MaxTokens)
	}
}

func TestAnthropicStructuredOutputUsesOutputConfigOnFirstParty(t *testing.T) {
	provider := spec.Provider{BaseURL: "https://api.anthropic.com/v1", API: spec.DialectAnthropicMessages}
	compat := resolveCompat("anthropic", provider, "claude-sonnet-4-5")
	req := ChatRequest{
		Provider:       "anthropic",
		Model:          "claude-sonnet-4-5",
		Messages:       []Message{{Role: "system", Content: "be brief"}, {Role: "user", Content: "hi"}},
		ResponseFormat: &ResponseFormat{Type: "json_schema", Name: "answer", Schema: json.RawMessage(`{"type":"object","properties":{"choice":{"type":"integer"}}}`), Strict: true},
	}
	req.least = &leastSetting{effort: "low"}
	out, err := anthropicRequestFrom(req, compat, false, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := encodeRequest(out, req)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		OutputConfig struct {
			Effort string `json:"effort"`
			Format *struct {
				Type   string          `json:"type"`
				Schema json.RawMessage `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.OutputConfig.Effort != "low" {
		t.Fatalf("output_config.effort = %q, want low", wire.OutputConfig.Effort)
	}
	if wire.OutputConfig.Format == nil || wire.OutputConfig.Format.Type != "json_schema" || !strings.Contains(string(wire.OutputConfig.Format.Schema), `"choice"`) {
		t.Fatalf("output_config.format = %+v, want the json_schema", wire.OutputConfig.Format)
	}
}

func TestAnthropicEffortKeepsAnExistingFormat(t *testing.T) {
	out := anthropicRequest{OutputConfig: &anthropicOutput{Format: &anthropicFormat{Type: "json_schema", Schema: json.RawMessage(`{"type":"object"}`)}}}
	setting := leastSetting{effort: "low"}
	setting.applyAnthropic(&out)
	if out.OutputConfig == nil || out.OutputConfig.Format == nil || out.OutputConfig.Format.Type != "json_schema" {
		t.Fatalf("output_config = %+v, want the format kept", out.OutputConfig)
	}
	if out.OutputConfig.Effort != "low" {
		t.Fatalf("output_config.effort = %q, want low beside the format", out.OutputConfig.Effort)
	}
}

func TestAnthropicStructuredOutputUsesSystemBlockElsewhere(t *testing.T) {
	provider := spec.Provider{BaseURL: "https://proxy.example/v1", API: spec.DialectAnthropicMessages}
	compat := resolveCompat("proxy", provider, "claude-sonnet-4-5")
	req := ChatRequest{
		Provider:       "proxy",
		Model:          "claude-sonnet-4-5",
		Messages:       []Message{{Role: "system", Content: "be brief"}, {Role: "user", Content: "hi"}},
		ResponseFormat: &ResponseFormat{Type: "json_schema", Name: "answer", Schema: json.RawMessage(`{"type":"object","properties":{"choice":{"type":"integer"}}}`), Strict: true},
	}
	out, err := anthropicRequestFrom(req, compat, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if out.OutputConfig != nil && out.OutputConfig.Format != nil {
		t.Fatalf("output_config.format was sent to a server that need not support it: %+v", out.OutputConfig)
	}
	if len(out.System) != 2 || !strings.Contains(out.System[1].Text, `"choice"`) {
		t.Fatalf("system = %+v, want the schema as an extra system block", out.System)
	}
}

func TestStreamBudgetIncludesToolArguments(t *testing.T) {
	a := anthropicStreamState{outputBytes: maxResponseBytes - 1}
	o := streamState{outputBytes: maxResponseBytes - 1}
	for _, err := range []error{
		a.apply([]byte(`{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{}"}}`), nil),
		o.apply([]byte(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`), nil),
	} {
		if err != ErrResponseTooLarge {
			t.Fatalf("tool argument limit returned %v", err)
		}
	}
}

func TestBudgetMatchesWireAfterEffortSelection(t *testing.T) {
	c := NewClient(spec.ModelConfig{
		Providers: map[string]spec.Provider{"custom": {API: spec.DialectAnthropicMessages}},
		MaxTokens: map[string]int{"openai/example": 1000},
	}, nil, nil, nil)
	for _, tc := range []struct {
		provider, model, effort string
		want                    int
	}{
		{"custom", "example:high", "low", 9216},
		{"openai", "example:none", "high", 3048},
		{"openai", "example", "", 1000},
		{"openai", "unspecified", "", 0},
		{"custom", "example", "", 8192},
	} {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			req := ChatRequest{Provider: tc.provider, Model: tc.model, ReasoningEffort: tc.effort}
			c.BudgetReply(&req, 32000, true)
			if req.MaxTokens != tc.want {
				t.Fatalf("reserved %d, want %d", req.MaxTokens, tc.want)
			}
			_, err := c.atEffort(t.Context(), req, func(_ context.Context, req ChatRequest) (ChatResponse, error) {
				tokens := wireRequestFrom(req, providerCompat{}).MaxTokens
				if req.Provider == "custom" {
					wire, err := anthropicRequestFrom(req, providerCompat{}, true, "")
					if err != nil {
						t.Fatal(err)
					}
					tokens = wire.MaxTokens
				}
				if tokens != tc.want {
					t.Fatalf("wire max_tokens = %d, want %d", tokens, tc.want)
				}
				return ChatResponse{}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
