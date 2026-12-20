package core

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
)

// readForRestore rebuilds the same bounded text history used for workflow
// switches. In-process API agents lose their session when the daemon exits.
// Neither tool output nor private reasoning belongs in a replayed prompt.
func readForRestore(dir, first string) (runs.HistoryRead, string, error) {
	var recent conversation.History
	asked := func(text string) {
		if text = strings.TrimSpace(text); text == "" || strings.HasPrefix(text, "/") {
			return
		}
		recent.Asked(text)
	}
	asked(first)
	history, err := runs.ReadEventsWith(dir, func(event runs.Event) {
		raw, ok := event.Data.(cbor.Raw)
		if !ok {
			return
		}
		switch agent.EventType(event.Type) {
		case EventUserMessage:
			var user UserMessageData
			if cbor.Unmarshal(raw, &user) == nil {
				asked(user.Text)
			}
		case agent.EventMessageChunk:
			var chunk agent.TextChunk
			if cbor.Unmarshal(raw, &chunk) == nil {
				recent.Said(chunk.Content.Text)
			}
		}
	})
	return history, recent.Render(), err
}
