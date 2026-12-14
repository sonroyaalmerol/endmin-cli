package failover_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
)

func TestClassify(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want failover.Kind
	}{
		{"nil", nil, failover.None},
		{"no key", llm.ErrNoKey, failover.NoKey},
		{"wrapped no key", fmt.Errorf("resolve: %w", llm.ErrNoKey), failover.NoKey},
		{"auth", llm.ErrAuth, failover.Auth},
		{"wrapped auth", fmt.Errorf("send: %w", llm.ErrAuth), failover.Auth},
		{"provider sentinel", llm.ErrProviderError, failover.Provider},
		{"http 429", &llm.HTTPError{Status: 429}, failover.RateLimit},
		{"http 402", &llm.HTTPError{Status: 402}, failover.Quota},
		{"http 401", &llm.HTTPError{Status: 401}, failover.Auth},
		{"http 500", &llm.HTTPError{Status: 500}, failover.Provider},
		{"http 503", &llm.HTTPError{Status: 503}, failover.Provider},
		{"http 404", &llm.HTTPError{Status: 404}, failover.Rejected},
		{"http 400", &llm.HTTPError{Status: 400, Body: "bad"}, failover.RequestRejected},
		{"http 422", &llm.HTTPError{Status: 422}, failover.RequestRejected},
		{"http 400 context length", &llm.HTTPError{Status: 400, Body: "context length exceeded"}, failover.RequestRejected},
		{"http 400 maximum context length", &llm.HTTPError{Status: 400, Body: "This model's maximum context length is 128000 tokens"}, failover.RequestRejected},
		{"http 409 conflict", &llm.HTTPError{Status: 409}, failover.Provider},
		{"wrapped http", fmt.Errorf("complete: %w", &llm.HTTPError{Status: 429}), failover.RateLimit},
		{"plain rate limit", errors.New("rate limit exceeded"), failover.RateLimit},
		{"plain too many requests", errors.New("too many requests"), failover.RateLimit},
		{"plain quota", errors.New("quota exceeded"), failover.Quota},
		{"plain unauthorized", errors.New("unauthorized"), failover.Auth},
		{"plain model not found", errors.New("model not found"), failover.Rejected},
		{"plain no api key", errors.New("no api key configured"), failover.NoKey},
		{"plain overloaded", errors.New("server overloaded, try again later"), failover.Provider},
		{"unknown", errors.New("boom"), failover.None},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := failover.Classify(tt.err); got != tt.want {
				t.Fatalf("Classify(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestClassifyText(t *testing.T) {
	tests := []struct {
		text string
		want failover.Kind
	}{
		{"", failover.None},
		{"rate limit exceeded", failover.RateLimit},
		{"quota", failover.Quota},
		{"unauthorized", failover.Auth},
		{"model not found", failover.Rejected},
		{"context length exceeded", failover.RequestRejected},
		{"context_length_exceeded", failover.RequestRejected},
		{"model does not support tools", failover.RequestRejected},
		{"no token", failover.NoKey},
		{"502 bad gateway", failover.Provider},
		{"something else", failover.None},
	}
	for _, tt := range tests {
		if got := failover.ClassifyText(tt.text); got != tt.want {
			t.Fatalf("ClassifyText(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestLabel(t *testing.T) {
	tests := map[failover.Kind]string{
		failover.None:            "",
		failover.NoKey:           "no API key",
		failover.Auth:            "authentication failed",
		failover.RateLimit:       "rate limited",
		failover.Quota:           "quota exhausted",
		failover.Provider:        "provider unavailable",
		failover.Rejected:        "model rejected",
		failover.StartFailed:     "session start failed",
		failover.Unavailable:     "model unavailable",
		failover.RequestRejected: "request rejected",
	}
	for kind, want := range tests {
		if got := failover.Label(kind); got != want {
			t.Fatalf("Label(%v) = %q, want %q", kind, got, want)
		}
	}
}

func TestWithForcesTheKind(t *testing.T) {
	err := failover.With(failover.StartFailed, errors.New("spawn failed"))
	if got := failover.Classify(err); got != failover.StartFailed {
		t.Fatalf("Classify = %v, want StartFailed", got)
	}
	if err.Error() != "spawn failed" {
		t.Fatalf("Error = %q", err.Error())
	}
	if failover.With(failover.Rejected, nil) != nil {
		t.Fatal("With(nil) must be nil")
	}
	wrapped := fmt.Errorf("start: %w", failover.With(failover.Rejected, errors.New("model not offered")))
	if got := failover.Classify(wrapped); got != failover.Rejected {
		t.Fatalf("wrapped Classify = %v, want Rejected", got)
	}
}

func TestLedgerDeadMarks(t *testing.T) {
	now := time.Unix(1000, 0)
	ledger := failover.NewLedger(func() time.Time { return now })
	for _, kind := range []failover.Kind{failover.NoKey, failover.Auth, failover.Rejected} {
		model := "openai/" + failover.Label(kind)
		ledger.Mark(model, kind, 0)
		ok, reason := ledger.Usable(model)
		if ok {
			t.Fatalf("%v: Usable = true, want false", kind)
		}
		if reason != failover.Label(kind) {
			t.Fatalf("%v: reason = %q, want %q", kind, reason, failover.Label(kind))
		}
		now = now.Add(24 * time.Hour)
		if ok, _ := ledger.Usable(model); ok {
			t.Fatalf("%v: Usable after a day = true, want false", kind)
		}
	}
	if ok, reason := ledger.Usable("unknown/model"); !ok || reason != "" {
		t.Fatalf("unknown model = %v %q, want usable", ok, reason)
	}
	ledger.Mark("openai/none", failover.None, 0)
	if ok, _ := ledger.Usable("openai/none"); !ok {
		t.Fatalf("None kind marked the model dead")
	}
}

func TestLedgerKeepsModelUsableAfterRequestRejected(t *testing.T) {
	ledger := failover.NewLedger(func() time.Time { return time.Unix(1000, 0) })
	ledger.Mark("openai/a", failover.RequestRejected, 0)
	if ok, reason := ledger.Usable("openai/a"); !ok || reason != "" {
		t.Fatalf("Usable = %v %q, want usable", ok, reason)
	}
}

func TestWalkAdvancesPastRequestRejected(t *testing.T) {
	now := time.Unix(1000, 0)
	ledger := failover.NewLedger(func() time.Time { return now })
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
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
	ledger := failover.NewLedger(func() time.Time { return now })
	tests := []struct {
		model    string
		kind     failover.Kind
		after    time.Duration
		cooldown time.Duration
	}{
		{"openai/rate", failover.RateLimit, 10 * time.Second, 10 * time.Second},
		{"openai/quota", failover.Quota, 0, 60 * time.Second},
		{"openai/provider", failover.Provider, 0, 30 * time.Second},
	}
	for _, tt := range tests {
		ledger.Mark(tt.model, tt.kind, tt.after)
		if ok, reason := ledger.Usable(tt.model); ok || reason != failover.Label(tt.kind) {
			t.Fatalf("%s: Usable = %v %q, want false %q", tt.model, ok, reason, failover.Label(tt.kind))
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
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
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
	ledger := failover.NewLedger(func() time.Time { return now })
	ledger.Mark("openai/a", failover.NoKey, 0)
	var skipped []string
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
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
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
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
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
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
	var exhausted *failover.ExhaustedError
	if errors.As(err, &exhausted) {
		t.Fatalf("unclassified error was wrapped as exhaustion")
	}
}

func TestWalkStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called := false
	_, err := failover.Walk(ctx, failover.WalkOptions{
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
	_, err := failover.Walk(ctx, failover.WalkOptions{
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
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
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
	var exhausted *failover.ExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("err = %v, want ExhaustedError", err)
	}
	if exhausted.Slot != "design" {
		t.Fatalf("Slot = %q, want design", exhausted.Slot)
	}
	want := []failover.Attempt{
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
