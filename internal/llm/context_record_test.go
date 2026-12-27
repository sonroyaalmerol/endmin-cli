package llm

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func TestCallRecordsSplitTheContextByPart(t *testing.T) {
	req := ChatRequest{
		Tools: []ToolSpec{{Name: "ab"}},
		Messages: []Message{
			{Role: "system", Content: "123"},
			{Role: "user", Content: "1234"},
			{Role: "assistant", ToolCalls: []ToolCall{{Arguments: "12345"}}},
			{Role: "tool", Content: "123456"},
		},
	}
	want := metrics.ContextBytes{System: 3, Schemas: 2, Dialogue: 9, ToolResults: 6}
	if got := callRecord(req, ChatResponse{}, time.Now(), 0).Context; got != want {
		t.Fatalf("context = %+v, want %+v so reports show what filled the prompt", got, want)
	}
}
