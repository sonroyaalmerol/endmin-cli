package llm_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"strings"
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want llm.FailoverKind
	}{
		{"nil", nil, llm.FailoverNone},
		{"no key", llm.ErrNoKey, llm.FailoverNoKey},
		{"wrapped no key", fmt.Errorf("resolve: %w", llm.ErrNoKey), llm.FailoverNoKey},
		{"auth", llm.ErrAuth, llm.FailoverAuth},
		{"wrapped auth", fmt.Errorf("send: %w", llm.ErrAuth), llm.FailoverAuth},
		{"provider sentinel", llm.ErrProviderError, llm.FailoverProvider},
		{"http 429", &llm.HTTPError{Status: 429}, llm.FailoverRateLimit},
		{"http 402", &llm.HTTPError{Status: 402}, llm.FailoverQuota},
		{"http 401", &llm.HTTPError{Status: 401}, llm.FailoverAuth},
		{"http 500", &llm.HTTPError{Status: 500}, llm.FailoverProvider},
		{"http 503", &llm.HTTPError{Status: 503}, llm.FailoverProvider},
		{"http 404", &llm.HTTPError{Status: 404}, llm.FailoverRejected},
		{"http 400", &llm.HTTPError{Status: 400, Body: "bad"}, llm.FailoverRequestRejected},
		{"http 422", &llm.HTTPError{Status: 422}, llm.FailoverRequestRejected},
		{"http 400 context length", &llm.HTTPError{Status: 400, Body: "context length exceeded"}, llm.FailoverRequestRejected},
		{"http 400 maximum context length", &llm.HTTPError{Status: 400, Body: "This model's maximum context length is 128000 tokens"}, llm.FailoverRequestRejected},
		{"http 409 conflict", &llm.HTTPError{Status: 409}, llm.FailoverProvider},
		{"wrapped http", fmt.Errorf("complete: %w", &llm.HTTPError{Status: 429}), llm.FailoverRateLimit},
		{"plain rate limit", errors.New("rate limit exceeded"), llm.FailoverRateLimit},
		{"plain too many requests", errors.New("too many requests"), llm.FailoverRateLimit},
		{"plain quota", errors.New("quota exceeded"), llm.FailoverQuota},
		{"plain unauthorized", errors.New("unauthorized"), llm.FailoverAuth},
		{"plain model not found", errors.New("model not found"), llm.FailoverRejected},
		{"plain no api key", errors.New("no api key configured"), llm.FailoverNoKey},
		{"plain overloaded", errors.New("server overloaded, try again later"), llm.FailoverProvider},
		{"unknown", errors.New("boom"), llm.FailoverNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := llm.FailoverClassify(tt.err); got != tt.want {
				t.Fatalf("Classify(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestClassifyText(t *testing.T) {
	tests := []struct {
		text string
		want llm.FailoverKind
	}{
		{"", llm.FailoverNone},
		{"rate limit exceeded", llm.FailoverRateLimit},
		{"quota", llm.FailoverQuota},
		{"unauthorized", llm.FailoverAuth},
		{"model not found", llm.FailoverRejected},
		{"context length exceeded", llm.FailoverRequestRejected},
		{"context_length_exceeded", llm.FailoverRequestRejected},
		{"model does not support tools", llm.FailoverRequestRejected},
		{"no token", llm.FailoverNoKey},
		{"502 bad gateway", llm.FailoverProvider},
		{"something else", llm.FailoverNone},
	}
	for _, tt := range tests {
		if got := llm.FailoverClassifyText(tt.text); got != tt.want {
			t.Fatalf("ClassifyText(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestLabel(t *testing.T) {
	tests := map[llm.FailoverKind]string{
		llm.FailoverNone:            "",
		llm.FailoverNoKey:           "no API key",
		llm.FailoverAuth:            "authentication failed",
		llm.FailoverRateLimit:       "rate limited",
		llm.FailoverQuota:           "quota exhausted",
		llm.FailoverProvider:        "provider unavailable",
		llm.FailoverRejected:        "model rejected",
		llm.FailoverStartFailed:     "session start failed",
		llm.FailoverUnavailable:     "model unavailable",
		llm.FailoverRequestRejected: "request rejected",
	}
	for kind, want := range tests {
		if got := llm.FailoverLabel(kind); got != want {
			t.Fatalf("Label(%v) = %q, want %q", kind, got, want)
		}
	}
}

func TestWithForcesTheKind(t *testing.T) {
	err := llm.FailoverWith(llm.FailoverStartFailed, errors.New("spawn failed"))
	if got := llm.FailoverClassify(err); got != llm.FailoverStartFailed {
		t.Fatalf("Classify = %v, want StartFailed", got)
	}
	if err.Error() != "spawn failed" {
		t.Fatalf("Error = %q", err.Error())
	}
	if llm.FailoverWith(llm.FailoverRejected, nil) != nil {
		t.Fatal("With(nil) must be nil")
	}
	wrapped := fmt.Errorf("start: %w", llm.FailoverWith(llm.FailoverRejected, errors.New("model not offered")))
	if got := llm.FailoverClassify(wrapped); got != llm.FailoverRejected {
		t.Fatalf("wrapped Classify = %v, want Rejected", got)
	}
}

func TestLedgerDeadMarks(t *testing.T) {
	now := time.Unix(1000, 0)
	ledger := llm.NewFailoverLedger(func() time.Time { return now })
	for _, kind := range []llm.FailoverKind{llm.FailoverNoKey, llm.FailoverAuth, llm.FailoverRejected} {
		model := "openai/" + llm.FailoverLabel(kind)
		ledger.Mark(model, kind, 0)
		ok, reason := ledger.Usable(model)
		if ok {
			t.Fatalf("%v: Usable = true, want false", kind)
		}
		if reason != llm.FailoverLabel(kind) {
			t.Fatalf("%v: reason = %q, want %q", kind, reason, llm.FailoverLabel(kind))
		}
		now = now.Add(24 * time.Hour)
		if ok, _ := ledger.Usable(model); ok {
			t.Fatalf("%v: Usable after a day = true, want false", kind)
		}
	}
	if ok, reason := ledger.Usable("unknown/model"); !ok || reason != "" {
		t.Fatalf("unknown model = %v %q, want usable", ok, reason)
	}
	ledger.Mark("openai/none", llm.FailoverNone, 0)
	if ok, _ := ledger.Usable("openai/none"); !ok {
		t.Fatalf("None kind marked the model dead")
	}
}

func TestLedgerKeepsModelUsableAfterRequestRejected(t *testing.T) {
	ledger := llm.NewFailoverLedger(func() time.Time { return time.Unix(1000, 0) })
	ledger.Mark("openai/a", llm.FailoverRequestRejected, 0)
	if ok, reason := ledger.Usable("openai/a"); !ok || reason != "" {
		t.Fatalf("Usable = %v %q, want usable", ok, reason)
	}
}

func TestWalkAdvancesPastRequestRejected(t *testing.T) {
	now := time.Unix(1000, 0)
	ledger := llm.NewFailoverLedger(func() time.Time { return now })
	model, err := llm.FailoverWalk(t.Context(), llm.FailoverWalkOptions{
		Slot:   "execute",
		List:   []string{"openai/a", "openai/b"},
		Ledger: ledger,
		Try: func(model string) error {
			if model == "openai/a" {
				return &llm.HTTPError{Status: 400, Body: "invalid request"}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if model != "openai/b" {
		t.Fatalf("model = %q, want openai/b", model)
	}
	if ok, reason := ledger.Usable("openai/a"); !ok {
		t.Fatalf("openai/a usable = %v %q, want usable", ok, reason)
	}
}

func TestLedgerCooldownsExpire(t *testing.T) {
	now := time.Unix(1000, 0)
	ledger := llm.NewFailoverLedger(func() time.Time { return now })
	tests := []struct {
		model    string
		kind     llm.FailoverKind
		after    time.Duration
		cooldown time.Duration
	}{
		{"openai/rate", llm.FailoverRateLimit, 10 * time.Second, 10 * time.Second},
		{"openai/quota", llm.FailoverQuota, 0, 60 * time.Second},
		{"openai/provider", llm.FailoverProvider, 0, 30 * time.Second},
	}
	for _, tt := range tests {
		ledger.Mark(tt.model, tt.kind, tt.after)
		if ok, reason := ledger.Usable(tt.model); ok || reason != llm.FailoverLabel(tt.kind) {
			t.Fatalf("%s: Usable = %v %q, want false %q", tt.model, ok, reason, llm.FailoverLabel(tt.kind))
		}
	}
	now = now.Add(9 * time.Second)
	if ok, _ := ledger.Usable("openai/rate"); ok {
		t.Fatalf("rate model usable before the cooldown expired")
	}
	now = now.Add(2 * time.Second)
	if ok, _ := ledger.Usable("openai/rate"); !ok {
		t.Fatalf("rate model not usable after the cooldown expired")
	}
	now = now.Add(20 * time.Second)
	if ok, _ := ledger.Usable("openai/provider"); !ok {
		t.Fatalf("provider model not usable after 30s")
	}
	now = now.Add(30 * time.Second)
	if ok, _ := ledger.Usable("openai/quota"); !ok {
		t.Fatalf("quota model not usable after 60s")
	}
}

func TestWalkSkipsAndSucceeds(t *testing.T) {
	var skipped []string
	tried := []string{}
	model, err := llm.FailoverWalk(t.Context(), llm.FailoverWalkOptions{
		Slot: "design",
		List: []string{"ollama-cloud/a", "openai/b", "openai/c"},
		Runnable: func(model string) (bool, string) {
			if model == "ollama-cloud/a" {
				return false, "no API key (Settings -> Providers -> Ollama Cloud)"
			}
			return true, ""
		},
		Try: func(model string) error {
			tried = append(tried, model)
			return nil
		},
		OnSkip: func(model, reason string) {
			skipped = append(skipped, model+"|"+reason)
		},
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if model != "openai/b" {
		t.Fatalf("model = %q, want openai/b", model)
	}
	wantTried := []string{"openai/b"}
	if fmt.Sprint(tried) != fmt.Sprint(wantTried) {
		t.Fatalf("tried = %v, want %v", tried, wantTried)
	}
	wantSkipped := []string{"ollama-cloud/a|no API key (Settings -> Providers -> Ollama Cloud)"}
	if fmt.Sprint(skipped) != fmt.Sprint(wantSkipped) {
		t.Fatalf("skipped = %v, want %v", skipped, wantSkipped)
	}
}

func TestWalkSkipsLedgerDeadModels(t *testing.T) {
	now := time.Unix(1000, 0)
	ledger := llm.NewFailoverLedger(func() time.Time { return now })
	ledger.Mark("openai/a", llm.FailoverNoKey, 0)
	var skipped []string
	model, err := llm.FailoverWalk(t.Context(), llm.FailoverWalkOptions{
		Slot:   "plan",
		List:   []string{"openai/a", "openai/a", "openai/b"},
		Ledger: ledger,
		Try:    func(string) error { return nil },
		OnSkip: func(model, reason string) {
			skipped = append(skipped, model+"|"+reason)
		},
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if model != "openai/b" {
		t.Fatalf("model = %q, want openai/b", model)
	}
	if len(skipped) != 1 || skipped[0] != "openai/a|no API key" {
		t.Fatalf("skipped = %v, want one dead skip", skipped)
	}
}

func TestWalkFailsOverOnClassifiedErrors(t *testing.T) {
	var skipped []string
	model, err := llm.FailoverWalk(t.Context(), llm.FailoverWalkOptions{
		Slot: "execute",
		List: []string{"openai/a", "openai/b", "openai/c"},
		Try: func(model string) error {
			if model == "openai/a" {
				return &llm.HTTPError{Status: 429}
			}
			if model == "openai/b" {
				return fmt.Errorf("start: %w", llm.ErrNoKey)
			}
			return nil
		},
		OnSkip: func(model, reason string) {
			skipped = append(skipped, model+"|"+reason)
		},
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if model != "openai/c" {
		t.Fatalf("model = %q, want openai/c", model)
	}
	want := []string{"openai/a|rate limited", "openai/b|no API key"}
	if fmt.Sprint(skipped) != fmt.Sprint(want) {
		t.Fatalf("skipped = %v, want %v", skipped, want)
	}
}

func TestWalkStopsOnOtherErrors(t *testing.T) {
	boom := errors.New("boom")
	calls := 0
	model, err := llm.FailoverWalk(t.Context(), llm.FailoverWalkOptions{
		Slot: "research",
		List: []string{"openai/a", "openai/b"},
		Try: func(string) error {
			calls++
			return boom
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if model != "" {
		t.Fatalf("model = %q, want empty", model)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	var exhausted *llm.FailoverExhaustedError
	if errors.As(err, &exhausted) {
		t.Fatalf("unclassified error was wrapped as exhaustion")
	}
}

func TestWalkStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called := false
	_, err := llm.FailoverWalk(ctx, llm.FailoverWalkOptions{
		Slot: "research",
		List: []string{"openai/a"},
		Try: func(string) error {
			called = true
			return nil
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if called {
		t.Fatalf("Try ran with a cancelled context")
	}
}

func TestWalkCancelsMidAttempt(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	_, err := llm.FailoverWalk(ctx, llm.FailoverWalkOptions{
		Slot: "research",
		List: []string{"openai/a"},
		Try: func(string) error {
			cancel()
			return &llm.HTTPError{Status: 500}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestWalkExhaustionListsEveryAttempt(t *testing.T) {
	model, err := llm.FailoverWalk(t.Context(), llm.FailoverWalkOptions{
		Slot: "design",
		List: []string{"ollama-cloud/a", "openai/b", "openai/c"},
		Runnable: func(model string) (bool, string) {
			if model == "ollama-cloud/a" {
				return false, "no API key (Settings -> Providers -> Ollama Cloud)"
			}
			return true, ""
		},
		Try: func(model string) error {
			if model == "openai/b" {
				return &llm.HTTPError{Status: 503}
			}
			return fmt.Errorf("start: %w", llm.ErrAuth)
		},
	})
	if model != "" {
		t.Fatalf("model = %q, want empty", model)
	}
	var exhausted *llm.FailoverExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("err = %v, want ExhaustedError", err)
	}
	if exhausted.Slot != "design" {
		t.Fatalf("Slot = %q, want design", exhausted.Slot)
	}
	want := []llm.FailoverAttempt{
		{Model: "ollama-cloud/a", Reason: "no API key (Settings -> Providers -> Ollama Cloud)"},
		{Model: "openai/b", Reason: "provider unavailable"},
		{Model: "openai/c", Reason: "authentication failed"},
	}
	if fmt.Sprint(exhausted.Attempts) != fmt.Sprint(want) {
		t.Fatalf("Attempts = %v, want %v", exhausted.Attempts, want)
	}
	text := err.Error()
	for _, part := range []string{"design", "ollama-cloud/a", "openai/b", "openai/c", "provider unavailable", "authentication failed"} {
		if !strings.Contains(text, part) {
			t.Fatalf("error %q does not mention %q", text, part)
		}
	}
}
