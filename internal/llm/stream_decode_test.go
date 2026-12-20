package llm

import (
	"strings"
	"testing"
)

// Each iteration decodes a complete response containing 1000 token deltas.
func BenchmarkStreamDecode(b *testing.B) {
	b.Run("AnthropicText", func(b *testing.B) {
		const delta = `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"token "}}`
		const stop = `data: {"type":"message_stop"}`
		wire := strings.Repeat("event: content_block_delta\n"+delta+"\n\n", 1000) + stop + "\n\n"
		b.ReportAllocs()
		for b.Loop() {
			r, err := readAnthropicEventStream(strings.NewReader(wire), func(Delta) {})
			if err != nil || len(r.Content) != 6000 {
				b.Fatalf("content bytes=%d, err=%v", len(r.Content), err)
			}
		}
	})
	b.Run("OpenAITool", func(b *testing.B) {
		const start = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"write"}}]}}]}`
		const delta = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"token "}}]}}]}`
		wire := start + "\n\n" + strings.Repeat(delta+"\n\n", 1000) + "data: [DONE]\n\n"
		b.ReportAllocs()
		for b.Loop() {
			r, err := readEventStream(strings.NewReader(wire), func(Delta) {})
			if err != nil || len(r.ToolCalls) != 1 || len(r.ToolCalls[0].Arguments) != 6000 {
				b.Fatalf("calls=%d, err=%v", len(r.ToolCalls), err)
			}
		}
	})
}

func TestStreamDoesNotReplayOmittedFields(t *testing.T) {
	t.Run("Anthropic", func(t *testing.T) {
		wire := strings.Join([]string{
			`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"once"}}`,
			`data: {"type":"content_block_delta","delta":{}}`,
			`data: {"type":"content_block_delta"}`,
			`data: {"type":"content_block_delta","delta":null}`,
			`data: {"type":"message_stop"}`,
		}, "\n\n")
		got, err := readAnthropicEventStream(strings.NewReader(wire), func(Delta) {})
		if err != nil || got.Content != "once" {
			t.Fatalf("content=%q, err=%v", got.Content, err)
		}
	})
	t.Run("OpenAI", func(t *testing.T) {
		wire := strings.Join([]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"first","arguments":"one"}},{"index":1,"id":"b","function":{"name":"second","arguments":"two"}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":1}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"!"}},{"index":1}]}}]}`,
			`data: {"choices":[{"delta":{}}]}`,
			"data: [DONE]",
		}, "\n\n")
		got, err := readEventStream(strings.NewReader(wire), func(Delta) {})
		if err != nil || len(got.ToolCalls) != 2 || got.ToolCalls[0].Arguments != "one!" || got.ToolCalls[1].Arguments != "two" {
			t.Fatalf("calls=%+v, err=%v", got.ToolCalls, err)
		}
	})
}
