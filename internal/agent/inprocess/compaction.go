package inprocess

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

func (s *session) policy() contextbudget.Policy {
	return contextbudget.Policy{Source: callSource, KeepStaleReads: s.keepStaleReads}
}

func callSource(call llm.ToolCall) string {
	return toolloop.CallSource(mcp.Unwrapped(call.Name, json.RawMessage(call.Arguments)))
}

func (s *session) budgetLocked(size int64) contextbudget.Budget {
	return contextbudget.Budget{Window: size, SchemaTokens: contextbudget.PromptTokens(nil, s.toolList), Calibration: s.calibration}
}

// compactHistory shrinks the conversation once its prompt passes the 80%
// watermark or a provider rejects the request for exceeding its context window.
func (s *session) compactHistory(ctx context.Context, budget contextbudget.Budget, trigger string) []llm.Message {
	s.mu.Lock()
	messagesBefore := len(s.history)
	tokensBefore := contextbudget.PromptTokens(s.history, nil)
	compacted := s.policy().Compact(s.history, budget.Target())
	if !budget.Fits(compacted) {
		out := slices.Clone(s.history)
		s.mu.Unlock()
		return out
	}
	changed := !slices.EqualFunc(compacted, s.history, sameMessage)
	// The generation tells the client that the prompt it injected may be
	// gone. It stays out of the cache key: see cacheKey.
	generation := s.applyHistoryLocked(compacted, changed)
	tokensAfter := contextbudget.PromptTokens(s.history, nil)
	messagesAfter := len(s.history)
	out := slices.Clone(s.history)
	s.mu.Unlock()
	if changed {
		// Tell the client, outside the lock, that the prompt it injected may be
		// gone. ACP cannot rewind a model's context, so the host re-injects the
		// persistent memory on the next prompt or tool result instead.
		if err := s.emit(compactionUpdate{SessionUpdate: acp.UpdateCompaction, CompactionUpdate: acp.CompactionUpdate{Generation: uint64(generation)}}); err != nil && s.logger != nil {
			s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
		}
		s.announceCompaction(ctx, trigger, tokensBefore, tokensAfter, messagesBefore, messagesAfter)
	}
	return out
}

func (s *session) applyHistoryLocked(history []llm.Message, bumpGen bool) int {
	if bumpGen {
		s.compactionGen++
	}
	s.history = history
	s.calibration = s.calibration.Rescaled(contextbudget.PromptTokens(s.history, s.toolList))
	return s.compactionGen
}

// sameMessage reports whether two messages carry the same replayable payload, so
// compaction can tell whether it actually changed anything.
func sameMessage(a, b llm.Message) bool {
	if a.Reasoning != b.Reasoning || len(a.Images) != len(b.Images) || a.Role != b.Role || a.Content != b.Content || a.ToolCallID != b.ToolCallID || a.Name != b.Name || len(a.ToolCalls) != len(b.ToolCalls) {
		return false
	}
	for i, img := range a.Images {
		if img.MediaType != b.Images[i].MediaType || !bytes.Equal(img.Data, b.Images[i].Data) {
			return false
		}
	}
	for i := range a.ToolCalls {
		if a.ToolCalls[i] != b.ToolCalls[i] {
			return false
		}
	}
	return true
}
