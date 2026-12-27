package llm

import (
	"strings"
	"testing"
	"time"
)

func BenchmarkCallRecord(b *testing.B) {
	req := ChatRequest{Model: "m", Messages: []Message{{Role: "system", Content: strings.Repeat("s", 4096)}}}
	for range 100 {
		req.Messages = append(req.Messages, Message{Role: "assistant", Content: "a"}, Message{Role: "tool", Content: strings.Repeat("t", 1024)})
	}
	started := time.Now()
	b.ReportAllocs()
	for b.Loop() {
		callRecord(req, ChatResponse{}, started, 0)
	}
}
