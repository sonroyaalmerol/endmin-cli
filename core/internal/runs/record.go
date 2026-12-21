package runs

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
)

// SessionRecord is what sessions were sent, said, called and got back,
// oldest first, for a session that carries their work on. Private reasoning
// stays out. Before prompts were kept, the user's messages stand for them.
func SessionRecord(events []Event, sessions ...string) string {
	sent := map[string]bool{}
	for _, event := range events {
		if event.Type == string(agent.EventPromptSent) {
			sent[event.SessionID] = true
		}
	}
	var parts []string
	var reply []byte
	add := func(format string, args ...any) {
		parts = append(parts, fmt.Sprintf(format, args...))
	}
	endReply := func() {
		if text := strings.TrimSpace(string(reply)); text != "" {
			add("## You said\n\n%s\n\n", text)
		}
		reply = reply[:0]
	}
	for _, event := range events {
		if !slices.Contains(sessions, event.SessionID) {
			continue
		}
		if event.Type == string(agent.EventMessageChunk) {
			if chunk, ok := dataAs[agent.TextChunk](event); ok {
				reply = append(reply, chunk.Content.Text...)
			}
			continue
		}
		switch event.Type {
		case string(agent.EventPromptSent):
			if prompt, ok := dataAs[agent.PromptSent](event); ok {
				endReply()
				add("## You were sent\n\n%s\n\n", strings.TrimSpace(prompt.Text))
				if prompt.Images > 0 {
					add("[%d images went with it; they are not kept here.]\n\n", prompt.Images)
				}
			}
		case string(EventUserMessage):
			if user, ok := dataAs[struct {
				Text string `json:"text"`
			}](event); ok && !sent[event.SessionID] {
				endReply()
				add("## The user said\n\n%s\n\n", strings.TrimSpace(user.Text))
			}
		case string(agent.EventToolCall):
			if call, ok := dataAs[acp.ToolCallUpdate](event); ok {
				endReply()
				add("## You called %s\n\n", toolName(call))
				if len(call.RawInput) > 0 {
					add("```json\n%s\n```\n\n", call.RawInput)
				}
			}
		case string(agent.EventToolCallUpdate):
			if call, ok := dataAs[acp.ToolCallUpdate](event); ok && (call.Status == acp.ToolStatusCompleted || call.Status == acp.ToolStatusFailed) {
				endReply()
				add("## %s %s\n\n%s\n\n", toolName(call), call.Status, toolOutput(call))
			}
		}
	}
	endReply()
	return strings.Join(parts, "")
}

func toolName(call acp.ToolCallUpdate) string {
	if call.Title != "" {
		return call.Title
	}
	if call.Name != "" {
		return call.Name
	}
	return call.ToolCallID
}

func toolOutput(call acp.ToolCallUpdate) string {
	var parts []string
	for _, content := range call.Content {
		switch {
		case content.Content != nil && content.Content.Text != "":
			parts = append(parts, content.Content.Text)
		case content.Path != "":
			parts = append(parts, fmt.Sprintf("Changed %s:\n%s", content.Path, content.NewText))
		}
	}
	if len(parts) == 0 && len(call.RawOutput) > 0 {
		parts = append(parts, string(call.RawOutput))
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

// dataAs reads an event's data as T, whether it is live or was read back.
func dataAs[T any](event Event) (T, bool) {
	var value T
	switch data := event.Data.(type) {
	case T:
		return data, true
	case cbor.Raw:
		return value, cbor.Unmarshal(data, &value) == nil
	case nil:
		return value, false
	default:
		raw, err := cbor.Marshal(data)
		return value, err == nil && cbor.Unmarshal(raw, &value) == nil
	}
}
