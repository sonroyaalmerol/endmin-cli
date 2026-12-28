package inprocess

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
)

type rateLimitedCompleter struct{}

func (rateLimitedCompleter) Complete(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{}, &llm.HTTPError{Status: 429}
}

type twoAccountSource struct{}

func (twoAccountSource) APIKey(context.Context, string) (string, error) { return "key-default", nil }

func (twoAccountSource) Accounts(string) ([]string, error) { return []string{"default", "work"}, nil }

func (twoAccountSource) Credential(_ context.Context, _, account string) (llm.Credential, error) {
	return llm.Credential{Key: "key-" + account, Account: account}, nil
}

func TestCompleteWithFailoverReportsAccountsExhaustedPerAccount(t *testing.T) {
	s := &session{id: "session-1", logger: slog.New(slog.DiscardHandler)}
	_, _, _, err := s.completeWithFailover(t.Context(), APIOptions{Client: rateLimitedCompleter{}, Accounts: twoAccountSource{}}, nil, nil, "", "openai/gpt-5")
	var exhausted *failover.ExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("err = %v, want *failover.ExhaustedError", err)
	}
	if len(exhausted.Attempts) != 1 || exhausted.Attempts[0].Model != "openai/gpt-5" {
		t.Fatalf("attempts = %+v, want one attempt for openai/gpt-5", exhausted.Attempts)
	}
	for _, want := range []string{"default rate limited", "work rate limited"} {
		if !strings.Contains(exhausted.Attempts[0].Reason, want) {
			t.Fatalf("attempt reason = %q, want it to carry %q", exhausted.Attempts[0].Reason, want)
		}
	}
}

const (
	largeModel   = "openai/large"
	mediumModel  = "mistral/medium"
	smallModel   = "zai/small"
	tinyModel    = "groq/tiny"
	largeWindow  = 128_000
	mediumWindow = 96_000
	smallWindow  = 8_000
	tinyWindow   = 2_000
	overflowBody = "maximum context length exceeded"
)

func modelWindow(model string) int {
	return map[string]int{largeModel: largeWindow, mediumModel: mediumWindow, smallModel: smallWindow, tinyModel: tinyWindow}[model]
}

type scriptedCompleter struct {
	errs     []error
	requests []llm.ChatRequest
}

func (c *scriptedCompleter) Complete(_ context.Context, request llm.ChatRequest) (llm.ChatResponse, error) {
	c.requests = append(c.requests, request)
	if n := len(c.requests); n <= len(c.errs) {
		return llm.ChatResponse{}, c.errs[n-1]
	}
	return llm.ChatResponse{FinishReason: "stop"}, nil
}

func runWithFallbacks(t *testing.T, content string, tools []llm.ToolSpec, fallbacks []string, errs ...error) []llm.ChatRequest {
	t.Helper()
	completer := &scriptedCompleter{errs: errs}
	s := &session{
		id:        "session-1",
		logger:    slog.New(slog.DiscardHandler),
		model:     largeModel,
		fallbacks: fallbacks,
		toolList:  tools,
		history:   []llm.Message{{Role: "user", Content: content}},
	}
	if _, err := s.run(t.Context(), APIOptions{Client: completer, ContextWindow: modelWindow}); err != nil {
		t.Fatal(err)
	}
	return completer.requests
}

func requestTokens(request llm.ChatRequest) int64 {
	return contextbudget.PromptTokens(request.Messages, request.Tools)
}

func TestFallbackPromptFitsEachSmallerWindow(t *testing.T) {
	limited := &llm.HTTPError{Status: 429}
	requests := runWithFallbacks(t, strings.Repeat("x", 80_000), compactionTools(), []string{smallModel, tinyModel}, limited, limited)
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want one for each model", len(requests))
	}
	if got := requestTokens(requests[0]); got < smallWindow {
		t.Fatalf("first prompt = %d tokens, want it too large for the fallback window of %d", got, smallWindow)
	}
	if got := requestTokens(requests[1]); got > smallWindow/2 || got <= tinyWindow/2 {
		t.Fatalf("first fallback prompt = %d tokens, want it sized for its own window of %d", got, smallWindow)
	}
	if got := requestTokens(requests[2]); got > tinyWindow/2 {
		t.Fatalf("second fallback prompt = %d tokens, want at most half its window of %d", got, tinyWindow)
	}
}

func TestFallbackCountsToolSchemasTowardsTheWatermark(t *testing.T) {
	tools := compactionTools()
	tools[0].Parameters = json.RawMessage(`{"description":"` + strings.Repeat("d", 2*smallWindow) + `"}`)
	content := strings.Repeat("x", 2*smallWindow)
	if got := contextbudget.PromptTokens([]llm.Message{{Role: "user", Content: content}}, nil); got*100 >= smallWindow*80 {
		t.Fatalf("precondition: messages alone = %d tokens, want them below the watermark", got)
	}
	requests := runWithFallbacks(t, content, tools, []string{smallModel}, &llm.HTTPError{Status: 429})
	if got := requests[1].Messages[0].Content; len(got) >= len(content) {
		t.Fatalf("fallback message = %d bytes, want it compacted because the schemas push the prompt over the watermark", len(got))
	}
}

func TestFallbackBelowTheWatermarkKeepsThePrompt(t *testing.T) {
	content := strings.Repeat("x", 3*smallWindow)
	requests := runWithFallbacks(t, content, compactionTools(), []string{smallModel}, &llm.HTTPError{Status: 429})
	if got := requests[1].Messages[0].Content; got != content {
		t.Fatalf("fallback message = %d bytes, want all %d because the prompt is below the watermark", len(got), len(content))
	}
}

func requestedModels(requests []llm.ChatRequest) []string {
	models := make([]string, 0, len(requests))
	for _, request := range requests {
		models = append(models, request.Provider+"/"+request.Model)
	}
	return models
}

func TestEachModelGetsItsOwnOverflowRetry(t *testing.T) {
	overflow := &llm.HTTPError{Status: 400, Body: overflowBody}
	requests := runWithFallbacks(t, strings.Repeat("x", 3*largeWindow), compactionTools(), []string{mediumModel}, overflow, overflow, overflow)
	if got, want := requestedModels(requests), []string{largeModel, largeModel, mediumModel, mediumModel}; !slices.Equal(got, want) {
		t.Fatalf("models = %v, want %v because compaction shrinks the prompt for each window", got, want)
	}
	if first, retry := requestTokens(requests[0]), requestTokens(requests[1]); retry > largeWindow/2 || retry >= first {
		t.Fatalf("first overflow retry = %d tokens, want fewer than %d and at most half the window of %d", retry, first, largeWindow)
	}
	if first, retry := requestTokens(requests[2]), requestTokens(requests[3]); retry > mediumWindow/2 || retry >= first {
		t.Fatalf("fallback overflow retry = %d tokens, want fewer than %d and at most half the window of %d", retry, first, mediumWindow)
	}
}

func TestOverflowAfterWatermarkCompactionMovesToTheNextModel(t *testing.T) {
	limited := &llm.HTTPError{Status: 429}
	overflow := &llm.HTTPError{Status: 400, Body: overflowBody}
	requests := runWithFallbacks(t, strings.Repeat("x", 80_000), compactionTools(), []string{smallModel, tinyModel}, limited, overflow)
	if before, after := requestTokens(requests[0]), requestTokens(requests[1]); before < smallWindow || after > smallWindow/2 {
		t.Fatalf("precondition: prompt went from %d to %d tokens, want the watermark to compact it for the window of %d", before, after, smallWindow)
	}
	if got, want := requestedModels(requests), []string{largeModel, smallModel, tinyModel}; !slices.Equal(got, want) {
		t.Fatalf("models = %v, want %v because a second compaction leaves the rejected prompt unchanged", got, want)
	}
}

func TestReplyReserveTracksTheActiveModelAndThinkingEffort(t *testing.T) {
	const window = 32000
	for _, tc := range []struct {
		name, model, effort string
		fallback            bool
		want                int
	}{
		{"custom", "anthropic/custom", "", false, 8192},
		{"thinking", "anthropic/custom", "high", false, 9216},
		{"fallback", "openai/first", "high", true, 9216},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &scriptedCompleter{}
			content := strings.Repeat("x", 23200*4)
			s := &session{id: "s", logger: slog.New(slog.DiscardHandler), model: tc.model, effort: tc.effort, history: []llm.Message{{Role: "user", Content: content}}}
			if tc.fallback {
				client.errs = []error{&llm.HTTPError{Status: 429}}
				s.fallbacks = []string{"anthropic/custom"}
			}
			if _, err := s.run(t.Context(), APIOptions{Client: client, ContextWindow: func(string) int { return window }}); err != nil {
				t.Fatal(err)
			}
			req := client.requests[len(client.requests)-1]
			if req.MaxTokens != tc.want || requestTokens(req)+int64(req.MaxTokens) > window {
				t.Fatalf("sent %d prompt tokens and %d reply tokens, want room for %d in %d", requestTokens(req), req.MaxTokens, tc.want, window)
			}
			if (req.Messages[0].Content == content) != (tc.effort == "") {
				t.Fatal("only the larger thinking reply should cause compaction")
			}
		})
	}
}

func TestImpossibleThinkingBudgetPreservesHistoryForFallback(t *testing.T) {
	c := &scriptedCompleter{}
	content := strings.Repeat("abc", 16000)
	s := &session{id: "s", logger: slog.New(slog.DiscardHandler), model: "anthropic/custom:high", history: []llm.Message{{Role: "user", Content: content}}, fallbacks: []string{largeModel}}
	window := func(model string) int {
		if model == largeModel {
			return largeWindow
		}
		return smallWindow
	}
	if _, err := s.run(t.Context(), APIOptions{Client: c, ContextWindow: window}); err != nil {
		t.Fatal(err)
	}
	if len(c.requests) != 1 || c.requests[0].Provider != "openai" || c.requests[0].Messages[0].Content != content {
		t.Fatalf("models = %v, want only the fallback with the full history", requestedModels(c.requests))
	}
}
