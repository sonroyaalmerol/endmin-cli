package llm

import (
	"strings"
	"testing"
)

func BenchmarkReasoningEncoding(b *testing.B) {
	req := ChatRequest{Model: "deepseek-v4.1-flash"}
	for i := 0; i < 40; i++ {
		req.Messages = append(req.Messages, Message{Role: "assistant", Content: "ok", Reasoning: strings.Repeat("this describes a solution to the user's question. ", 80)}, Message{Role: "tool", Content: strings.Repeat("results ", 300)})
	}
	for b.Loop() {
		wire := wireRequestFrom(req, providerCompat{returnsReasoning: true})
		if _, err := encodeRequest(wire, req); err != nil {
			b.Fatal(err)
		}
	}
}
