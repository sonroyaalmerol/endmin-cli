package llm

import (
	"encoding/json"
	"strings"
	"testing"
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
