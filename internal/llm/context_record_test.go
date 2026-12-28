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
	req.MaxTokens = 16000
	(&Client{}).BudgetReply(&req, 20000, true)
	record := callRecord(req, ChatResponse{}, time.Now(), 0)
	if record.ContextWindow != 20000 || record.ReplyLimit != 10000 {
		t.Fatalf("recorded window %d and reply %d, want 20000 and 10000", record.ContextWindow, record.ReplyLimit)
	}
	want := metrics.ContextBytes{Offered: 1, System: 3, Schemas: 2, Dialogue: 9, ToolResults: 6}
	if got := record.Context; got != want {
		t.Fatalf("context = %+v, want %+v so reports show what filled the prompt", got, want)
	}
}

func TestPromptReportsNestedSectionsWithoutDoubleCounting(t *testing.T) {
	const memory = "<persistent-memory>rules</persistent-memory>"
	const working = "<working-context run=\"id\">state</working-context>"
	got := callRecord(ChatRequest{Messages: []Message{
		{Role: "system", Content: memory}, {Role: "assistant", ToolCalls: []ToolCall{{ID: "a", Name: "read_file"}}}, {Role: "tool", ToolCallID: "a", Content: "source" + working},
	}}, ChatResponse{}, time.Now(), 0).Context
	if got.Memory != int64(len(memory)) || got.Working != int64(len(working)) || got.Source != 6 || got.ToolResults != 6+got.Working {
		t.Fatalf("breakdown %+v", got)
	}
}
