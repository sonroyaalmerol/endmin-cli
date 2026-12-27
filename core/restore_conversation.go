package core

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
)

// readForRestore reads back the conversation's transcript. A run kept before
// the transcript was has none; its messages and answers make one, whole.
// Neither tool output nor private reasoning belongs in it.
func readForRestore(agentDir, id, first string) (runs.HistoryRead, []transcript.Item, error) {
	var kept, derived []transcript.Item
	var reply []byte
	endReply := func() {
		if text := strings.TrimSpace(string(reply)); text != "" {
			derived = append(derived, transcript.Item{Kind: transcript.Answered, Text: text})
		}
		reply = reply[:0]
	}
	asked := func(text string) {
		if text = strings.TrimSpace(text); text == "" || strings.HasPrefix(text, "/") {
			return
		}
		endReply()
		derived = append(derived, transcript.Item{Kind: transcript.Asked, Text: text})
	}
	asked(first)
	history, err := runs.ReadEventsWith(agentDir, id, func(event runs.Event) {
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
				reply = append(reply, chunk.Content.Text...)
			}
		case EventTranscript:
			var item transcript.Item
			if cbor.Unmarshal(raw, &item) == nil {
				kept = append(kept, item)
			}
		}
	})
	endReply()
	if len(kept) == 0 {
		kept = derived
	}
	return history, kept, err
}
