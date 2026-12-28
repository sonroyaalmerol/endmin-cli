package inprocess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

func (s *session) begin(cancel context.CancelFunc) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrSessionClosed
	}
	if s.running {
		return ErrPromptBusy
	}
	s.running = true
	s.cancel = cancel
	if s.cancelled {
		cancel()
	}
	return nil
}

func (s *session) end() {
	s.mu.Lock()
	s.running = false
	s.cancel = nil
	s.cancelled = false
	s.mu.Unlock()
}

func (s *session) cancelPrompt() {
	s.mu.Lock()
	s.cancelled = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *session) wasCancelled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancelled
}

func (s *session) appendUser(text string, images []llm.Image) {
	s.mu.Lock()
	s.history = append(s.history, llm.Message{Role: "user", Content: text, Images: images})
	s.mu.Unlock()
}

func (s *session) appendAssistant(content, reasoning string, calls []llm.ToolCall) {
	s.mu.Lock()
	s.history = append(s.history, llm.Message{Role: "assistant", Content: content, Reasoning: reasoning, ToolCalls: slices.Clone(calls)})
	s.mu.Unlock()
}

func (s *session) setMode(mode string) {
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}

func (s *session) setModel(model string) {
	s.mu.Lock()
	s.model = model
	s.mu.Unlock()
}

func (s *session) setFallbacks(models []string) {
	s.mu.Lock()
	s.fallbacks = slices.Clone(models)
	s.mu.Unlock()
}

func (s *session) nextFallback() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.fallbacks) > 0 {
		next := s.fallbacks[0]
		s.fallbacks = s.fallbacks[1:]
		if next == "" || next == s.model {
			continue
		}
		if ok, _ := s.ledger.Usable(next); !ok {
			continue
		}
		return next, true
	}
	return "", false
}

func (s *session) setEffort(effort string) {
	s.mu.Lock()
	s.effort = effort
	s.mu.Unlock()
}

func (s *session) compactionGeneration() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compactionGen
}

// promptTokens reports the prompt size of the last completion.
func (s *session) promptTokens() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calibration.Reported
}

// recordPromptTokens stores the prompt size that drives the compaction
// watermark. A provider that omits the count still moves the watermark, because
// a zero would otherwise disable compaction for the whole session.
func (s *session) recordPromptTokens(tokens int64) {
	s.mu.Lock()
	if tokens <= 0 {
		tokens = contextbudget.PromptTokens(s.history, nil)
	}
	s.calibration = contextbudget.Calibration{Reported: tokens, Estimated: contextbudget.PromptTokens(s.history, s.toolList)}
	s.mu.Unlock()
}

func (s *session) run(ctx context.Context, opts APIOptions) (acp.StopReason, error) {
	ctx = metrics.WithScope(ctx, metrics.CallScope{RunID: s.runID, SessionID: s.id, Operation: "chat"})
	stalls := progress.NewStall()
	staleTurns := 0
	for turn := 0; opts.MaxTurns <= 0 || turn < opts.MaxTurns; turn++ {
		if err := ctx.Err(); err != nil {
			return s.stopReason(err)
		}
		s.mu.Lock()
		messages := slices.Clone(s.history)
		model := s.model
		effort := s.effort
		tools := slices.Clone(s.toolList)
		s.mu.Unlock()
		size := contextSize(opts.ContextWindow, model)
		sentAt := opts.now()
		gen := s.compactionGeneration()
		// A cold cache rewrites the whole prompt anyway, so stale tool output
		// is dropped before that rewrite rather than after the next one.
		if s.cacheCold(sentAt, model) {
			messages = s.maskColdHistory(ctx, size)
		}
		response, used, sent, err := s.completeWithFailover(ctx, opts, messages, tools, effort, model)
		if err != nil {
			if ctx.Err() != nil {
				return s.stopReason(err)
			}
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return s.stopReason(err)
		}
		if s.compactionGeneration() != gen {
			stalls.Clear()
			staleTurns = 0
		}
		cacheUsage, _ := llm.ParseUsage(response.Usage)
		usedSize := contextSize(opts.ContextWindow, used)
		expiresAt := s.recordCacheUse(ctx, sentAt, used, s.retention(opts, used), s.cacheFloor(opts, used), opts.assumeCache(used), cacheUsage, usedSize, opts.now(), opts.CacheLearner)
		if usage, ok := parseUsage(response.Usage, sent, tools); ok {
			s.recordPromptTokens(usage.Meta.PromptTokens)
			usage.Size = usedSize
			if !expiresAt.IsZero() {
				// The client cannot see the cache go cold while the session is
				// idle, so it is told when that happens instead.
				usage.Meta.CacheExpiresAt = expiresAt.UnixMilli()
			}
			if err := s.emit(usageUpdate{SessionUpdate: acp.UpdateUsage, UsageUpdate: usage}); err != nil {
				s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
			}
		}
		calls := s.normalizeCalls(response.ToolCalls)
		s.appendAssistant(response.Content, response.Reasoning, calls)
		if len(calls) == 0 {
			if response.FinishReason == "length" {
				return acp.StopMaxTokens, nil
			}
			return acp.StopEndTurn, nil
		}
		// A reply that ran out of tokens ends inside its last call, whose
		// arguments are then incomplete: running it would act on nothing.
		var cut []llm.ToolCall
		if response.FinishReason == "length" {
			calls, cut = calls[:len(calls)-1], calls[len(calls)-1:]
		}
		results := s.callTools(ctx, calls)
		if err := ctx.Err(); err != nil {
			return s.stopReason(err)
		}
		for _, call := range cut {
			s.refuseCut(ctx, call)
		}
		if msgs := s.pullSteering(ctx); len(msgs) > 0 {
			stalls.Clear()
			staleTurns = 0
			for _, msg := range msgs {
				s.appendUser(msg, nil)
				if err := s.emit(messageChunk{SessionUpdate: acp.UpdateUserMessageChunk, Content: acp.TextBlock(msg)}); err != nil {
					s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
				}
			}
		}
		if len(cut) > 0 || len(calls) > 0 && !toolloop.IsWaitOnly(calls) {
			fresh := false
			for i, call := range calls {
				if stalls.Add(call.Name, call.Arguments, results[i].Content) {
					fresh = true
				}
			}
			for _, call := range cut {
				if stalls.Add(call.Name, call.Arguments, cutCallText) {
					fresh = true
				}
			}
			if fresh {
				staleTurns = 0
			} else {
				staleTurns++
				if staleTurns > 1 {
					return acp.StopMaxTurnRequests, nil
				}
				s.appendUser(toolloop.StallNotice, nil)
			}
		}
	}
	return acp.StopMaxTurnRequests, nil
}

func (s *session) pullSteering(ctx context.Context) []string {
	if s.noSteer.Load() || s.conn == nil {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, steerTimeout)
	defer cancel()
	var result acp.TakeSteeringResult
	if err := s.conn.Call(callCtx, acp.MethodTakeSteering, acp.TakeSteeringParams{SessionID: s.id}, &result); err != nil {
		var rpcErr *acp.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == acp.CodeMethodNotFound {
			s.noSteer.Store(true)
			return nil
		}
		s.logger.Debug("apiagent: take steering", "error", err)
		return nil
	}
	return result.Messages
}

type partialCompletionError struct{ err error }

func (e *partialCompletionError) Error() string { return "partial completion" }

func (s *session) requestBudget(opts APIOptions, model string, request *llm.ChatRequest) contextbudget.Budget {
	size := contextSize(opts.ContextWindow, model)
	_, stream := opts.Client.(StreamCompleter)
	client, ok := opts.Client.(interface {
		BudgetReply(*llm.ChatRequest, int64, bool)
	})
	if !ok {
		client = &llm.Client{}
	}
	client.BudgetReply(request, size, stream)
	s.mu.Lock()
	budget := s.budgetLocked(size)
	s.mu.Unlock()
	budget.Output = int64(request.MaxTokens)
	return budget
}

func (s *session) completeWithFailover(ctx context.Context, opts APIOptions, messages []llm.Message, tools []llm.ToolSpec, effort, model string) (llm.ChatResponse, string, []llm.Message, error) {
	attempts := make([]failover.Attempt, 0, 1)
	compacted := false
	for {
		provider, id, ok := splitModel(model)
		if !ok {
			return llm.ChatResponse{}, model, messages, fmt.Errorf("the model %q must be provider/model", model)
		}
		request := llm.ChatRequest{
			Provider:        provider,
			Model:           id,
			Messages:        messages,
			Tools:           tools,
			ReasoningEffort: effort,
			// One cache key per session and provider: the system prompt,
			// the tool list and the earlier turns are the prefix the
			// provider can cache.
			CacheKey:       s.cacheKey(provider),
			CacheRetention: s.retention(opts, model),
		}
		budget := s.requestBudget(opts, model, &request)
		tokens := budget.Calibration.Grown(contextbudget.PromptTokens(messages, tools))
		if budget.Exceeded(tokens) && budget.Fits(nil) {
			messages = s.compactHistory(ctx, budget, watermarkTrigger)
			request.Messages = messages
		}
		var response llm.ChatResponse
		err := failover.WalkAccounts(ctx, failover.AccountWalkOptions{
			Provider: provider,
			Model:    model,
			Source:   opts.Accounts,
			Metrics:  s.recorder(),
			Try: func(attemptCtx context.Context, _ string) error {
				if !budget.Fits(messages) {
					return failover.With(failover.RequestRejected, contextbudget.ErrWindow)
				}
				var partial bool
				var completeErr error
				response, partial, completeErr = s.complete(attemptCtx, opts.Client, request)
				if completeErr != nil && partial {
					return &partialCompletionError{err: completeErr}
				}
				return completeErr
			},
			OnSwitch: func(from, to, reason string) {
				s.setAccount(provider, from, to, reason)
			},
		})
		var partialErr *partialCompletionError
		if errors.As(err, &partialErr) {
			return llm.ChatResponse{}, model, messages, partialErr.err
		}
		if err == nil {
			return response, model, messages, nil
		}
		if ctx.Err() != nil {
			return llm.ChatResponse{}, model, messages, err
		}
		kind := failover.Classify(err)
		if kind == failover.None {
			return llm.ChatResponse{}, model, messages, err
		}
		// A context-overflow rejection is our own prompt's fault, not the
		// model's: compact once and retry the same model before benching it.
		if kind == failover.RequestRejected && !compacted && failover.IsContextOverflow(err) {
			compacted = true
			rejected := messages
			messages = s.compactHistory(ctx, budget, "overflow")
			if !slices.EqualFunc(messages, rejected, sameMessage) {
				continue
			}
		}
		reason, message := failover.FailureText(err, kind)
		s.ledger.Mark(model, kind, failover.Cooldown(err, kind))
		attempts = append(attempts, failover.Attempt{Model: model, Reason: message})
		next, ok := s.nextFallback()
		if !ok {
			return llm.ChatResponse{}, model, messages, &failover.ExhaustedError{Slot: "model", Attempts: attempts}
		}
		s.switchModel(model, next, reason)
		fromProvider, fromModel := metrics.SplitModelRef(model)
		toProvider, toModel := metrics.SplitModelRef(next)
		s.recorder().RecordFailover(s.scopeContext(ctx), metrics.FailoverRecord{
			FromProvider: fromProvider,
			FromModel:    fromModel,
			ToProvider:   toProvider,
			ToModel:      toModel,
			Reason:       reason,
		})
		model = next
		compacted = false
	}
}

// cacheKey scopes the prompt cache key to the session and the provider. It
// deliberately ignores the compaction generation. Providers match a cached
// prefix byte for byte, so an entry for the old prompt can never answer the
// compacted one; the key only routes the request to the machine that holds
// the session's entries. Compaction keeps the system prompt, the tool list and
// every message before the first placeholder unchanged, and a new key would
// send the request away from the cache that still holds them.
func (s *session) cacheKey(provider string) string {
	return fmt.Sprintf("%s:%s", s.id, provider)
}

// switchModel records the model change and tells the client about it.
func (s *session) switchModel(previous, next, reason string) {
	s.setModel(next)
	if err := s.emit(configOptionUpdate{
		SessionUpdate: acp.UpdateConfigOption,
		ConfigOptions: []acp.ConfigOption{{ID: modelConfigID, CurrentValue: next}},
	}); err != nil {
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
	}
	if err := s.emitMessage(fmt.Sprintf("Switched to %s (%s: %s)", next, previous, reason)); err != nil {
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
	}
}

func (s *session) setAccount(provider, from, to, reason string) {
	if err := s.emit(acp.AccountUpdate{
		SessionUpdate: acp.UpdateAccount,
		Provider:      provider,
		Account:       to,
		From:          from,
		Reason:        reason,
	}); err != nil {
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
	}
}

func (s *session) complete(ctx context.Context, client Completer, request llm.ChatRequest) (llm.ChatResponse, bool, error) {
	streamer, ok := client.(StreamCompleter)
	if !ok {
		response, err := client.Complete(ctx, request)
		if err != nil {
			return llm.ChatResponse{}, false, err
		}
		if err := ctx.Err(); err != nil {
			return llm.ChatResponse{}, false, err
		}
		if response.Reasoning != "" {
			if err := s.emitThought(response.Reasoning); err != nil {
				return llm.ChatResponse{}, false, err
			}
		}
		if response.Content != "" {
			if err := s.emitMessage(response.Content); err != nil {
				return llm.ChatResponse{}, false, err
			}
		}
		return response, false, nil
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var emitErr error
	partial := false
	response, err := streamer.Stream(streamCtx, request, func(delta llm.Delta) {
		if emitErr != nil {
			return
		}
		if delta.Reasoning != "" {
			// Reasoning already reached the client too, so a retry on another
			// model would show two chains of thought for one reply.
			partial = true
			if err := s.emitThought(delta.Reasoning); err != nil {
				emitErr = err
				cancel()
				return
			}
		}
		if delta.Content != "" {
			partial = true
			if err := s.emitMessage(delta.Content); err != nil {
				emitErr = err
				cancel()
			}
		}
	})
	if emitErr != nil {
		return llm.ChatResponse{}, partial, emitErr
	}
	if err != nil {
		return llm.ChatResponse{}, partial, err
	}
	return response, partial, nil
}

func (s *session) emitThought(text string) error {
	return s.emit(messageChunk{SessionUpdate: acp.UpdateAgentThoughtChunk, Content: acp.TextBlock(text)})
}

func (s *session) emitMessage(text string) error {
	return s.emit(messageChunk{SessionUpdate: acp.UpdateAgentMessageChunk, Content: acp.TextBlock(text)})
}

func (s *session) stopReason(err error) (acp.StopReason, error) {
	if s.wasCancelled() {
		return acp.StopCancelled, nil
	}
	return "", err
}

// callTools runs the calls of one turn, those that only read together, and
// records an answer to each: a call that a cancellation cut off is cancelled.
func (s *session) callTools(ctx context.Context, calls []llm.ToolCall) []llm.Message {
	results := make([]llm.Message, len(calls))
	for i := range calls {
		results[i] = llm.Message{Role: roleTool, ToolCallID: calls[i].ID, Content: "cancelled"}
	}
	parallel := func(i int) bool {
		binding, ok := s.tool(calls[i].Name)
		return ok && binding.parallel
	}
	toolloop.RunCalls(len(calls), parallel, func(i int) bool {
		if ctx.Err() != nil {
			return false
		}
		result, answered := s.callTool(ctx, calls[i])
		if !answered {
			return false
		}
		results[i] = result
		return true
	})
	s.mu.Lock()
	if prior := compactionPolicy.AfterEdits(s.history, calls, results); len(prior) > 0 && &prior[0] != &s.history[0] {
		s.history = prior
		s.calibration = s.calibration.Rescaled(contextbudget.PromptTokens(prior, s.toolList))
	}
	s.history = append(s.history, results...)
	s.mu.Unlock()
	return results
}

// callTool runs one call; answered is false when a cancellation cut it off.
func (s *session) callTool(ctx context.Context, call llm.ToolCall) (llm.Message, bool) {
	answer := llm.Message{Role: roleTool, ToolCallID: call.ID, Failed: true}
	started := time.Now()
	args := json.RawMessage(call.Arguments)
	if len(args) == 0 || !json.Valid(args) || isNullJSON(args) {
		args = json.RawMessage(`{}`)
	}
	binding, ok := s.tool(call.Name)
	if !ok {
		answer.Content = "error: unknown tool " + call.Name
		s.recordToolCall(ctx, call, metrics.ToolError, started, answer.Content)
		return answer, true
	}
	server := binding.server
	ran := call
	name, ranArgs := mcp.Unwrapped(call.Name, args)
	ran.Name, ran.Arguments = name, string(ranArgs)
	title := "mcp_" + server + "_" + name
	kind := toolKind(name)
	input := bridgeInput(server, name, ranArgs)
	if err := s.emit(toolCallUpdate{
		SessionUpdate: acp.UpdateToolCall,
		ToolCallID:    call.ID,
		Title:         title,
		Kind:          kind,
		Status:        acp.ToolStatusInProgress,
		RawInput:      input,
	}); err != nil {
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
	}
	result, err := binding.link.call(ctx, call.Name, args, binding.parallel)
	if err != nil {
		answer.Content = "error: " + err.Error()
		s.emitToolResult(call.ID, title, kind, input, answer.Content, true)
		s.recordToolCall(ctx, ran, metrics.ToolError, started, answer.Content)
		return answer, ctx.Err() == nil
	}
	text := spill.Clip(result.Text, toolloop.MaxToolTextBytes)
	s.emitToolResult(call.ID, title, kind, input, text, result.IsError)
	status := metrics.ToolOK
	if result.IsError {
		status = metrics.ToolError
	}
	s.recordToolCall(ctx, ran, status, started, text)
	answer.Content, answer.Images, answer.Failed = text, result.Images, result.IsError || toolloop.ReportsFailure(name, result.Text)
	return answer, true
}

// refuseCut answers a call the output limit cut off without running it.
func (s *session) refuseCut(ctx context.Context, call llm.ToolCall) {
	binding, _ := s.tool(call.Name)
	title := "mcp_" + binding.server + "_" + call.Name
	s.emitToolResult(call.ID, title, toolKind(call.Name), bridgeInput(binding.server, call.Name, json.RawMessage(`{}`)), cutCallText, true)
	s.recordToolCall(ctx, call, metrics.ToolError, time.Now(), cutCallText)
	s.mu.Lock()
	s.history = append(s.history, llm.Message{Role: roleTool, ToolCallID: call.ID, Content: cutCallText, Failed: true})
	s.mu.Unlock()
}

func (s *session) recordToolCall(ctx context.Context, call llm.ToolCall, status string, started time.Time, text string) {
	s.mu.Lock()
	model := s.model
	s.mu.Unlock()
	provider, id := metrics.SplitModelRef(model)
	s.recorder().RecordToolCall(s.scopeContext(ctx), metrics.ToolRecord{
		ReadLines:   metrics.ReadLines(call.Name, call.Arguments, text),
		Name:        call.Name,
		Status:      status,
		Duration:    time.Since(started),
		ResultBytes: int64(len(text)),
		Provider:    provider,
		Model:       id,
		Skill:       toolloop.SkillOf(call.Name, []byte(call.Arguments)),
		Input:       metrics.InputDigest(call.Arguments),
		Verifies:    status == metrics.ToolOK && call.Name == toolloop.RunProgramToolName && toolloop.NativeCheck(call.Arguments) && toolloop.CommandSucceeded(text),
	})
}

func (s *session) announceCompaction(ctx context.Context, trigger string, before, after int64, messagesBefore, messagesAfter int) {
	s.mu.Lock()
	model := s.model
	s.mu.Unlock()
	provider, id := metrics.SplitModelRef(model)
	s.recorder().RecordCompaction(s.scopeContext(ctx), metrics.CompactionRecord{
		Provider:       provider,
		Model:          id,
		Trigger:        trigger,
		TokensBefore:   before,
		TokensAfter:    after,
		TokensSaved:    max(before-after, 0),
		MessagesBefore: messagesBefore,
		MessagesAfter:  messagesAfter,
	})
}

// recorder tolerates a session built outside newSession, whose metrics stay nil.
func (s *session) recorder() metrics.Recorder {
	return metrics.OrNop(s.metrics)
}

// scopeContext stamps the session's run and id onto the context so records
// emitted from paths outside run still carry them, while keeping any outer
// stage or role.
func (s *session) scopeContext(ctx context.Context) context.Context {
	return metrics.WithScope(ctx, metrics.CallScope{RunID: s.runID, SessionID: s.id})
}

func (s *session) tool(name string) (toolBinding, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	binding, ok := s.tools[name]
	return binding, ok
}

func (s *session) emitToolResult(id, title, kind string, input json.RawMessage, text string, failed bool) {
	status := acp.ToolStatusCompleted
	if failed {
		status = acp.ToolStatusFailed
	}
	err := s.emit(toolCallUpdate{
		SessionUpdate: acp.UpdateToolCallUpdate,
		ToolCallID:    id,
		Title:         title,
		Kind:          kind,
		Status:        status,
		RawInput:      input,
		Content: []acp.ToolCallContent{{
			Type:    "content",
			Content: &acp.ContentBlock{Type: "text", Text: text},
		}},
	})
	if err != nil {
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
	}
}

func (s *session) emit(update any) error {
	if s.conn == nil {
		return ErrSessionClosed
	}
	return s.conn.Notify(acp.MethodSessionUpdate, sessionUpdateEnvelope{SessionID: s.id, Update: update})
}

func (s *session) close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	cancel := s.cancel
	servers := s.servers
	s.servers = nil
	s.mu.Unlock()
	s.stopColdTimer()
	if cancel != nil {
		cancel()
	}
	var err error
	for _, server := range servers {
		err = errors.Join(err, server.close())
	}
	return err
}

// normalizeCalls gives every call a session-scoped monotonic id. A provider may
// omit an id or reuse one across turns, and either way the tool_call_id pairing
// of the next request would collide. The ID is always minted, never inherited,
// so a resumed transcript cannot replay an id the session already answered with.
func (s *session) normalizeCalls(calls []llm.ToolCall) []llm.ToolCall {
	out := slices.Clone(calls)
	for i := range out {
		s.callSeq++
		out[i].ID = fmt.Sprintf("%s%d", callIDPrefix, s.callSeq)
	}
	return out
}
