package llm

import (
	"context"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
)

// gateMessages is the last check before a request leaves for a model: it
// covers what any caller may have forgotten. Messages are copied only when one
// of them changes.
func gateMessages(ctx context.Context, gate *modelio.Gate, model string, messages []Message) []Message {
	if gate == nil || len(messages) == 0 {
		return messages
	}
	out := messages
	change := func(i int) *Message {
		if &out[0] == &messages[0] {
			out = append([]Message(nil), messages...)
		}
		return &out[i]
	}
	source := "a message to " + model
	for i := range messages {
		if clean := gate.ToModel(ctx, modelio.Input{Source: source, Text: messages[i].Content}); clean != messages[i].Content {
			change(i).Content = clean
		}
		for j, call := range messages[i].ToolCalls {
			if clean := gate.ToModel(ctx, modelio.Input{Source: source, Text: call.Arguments}); clean != call.Arguments {
				m := change(i)
				m.ToolCalls = append([]ToolCall(nil), m.ToolCalls...)
				m.ToolCalls[j].Arguments = clean
			}
		}
	}
	return out
}
