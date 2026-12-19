package inprocess

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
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
	_, _, err := s.completeWithFailover(t.Context(), APIOptions{Client: rateLimitedCompleter{}, Accounts: twoAccountSource{}}, nil, nil, "", "openai/gpt-5", contextSize(nil, "openai/gpt-5"))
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
