package failover_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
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

func codedError(status int, code string) *llm.HTTPError {
	return &llm.HTTPError{Status: status, Body: fmt.Sprintf(`{"error":{"code":%q}}`, code)}
}

const upgradeRequired = "upgrade_required"

func TestClassifySeparatesRefusalsFromAuthFailures(t *testing.T) {
	tests := []struct {
		name string
		err  *llm.HTTPError
		want failover.Kind
	}{
		{"invalid key", codedError(401, "authentication_error"), failover.Auth},
		{"plan upgrade", codedError(403, upgradeRequired), failover.Auth},
		{"unknown 403", codedError(403, "permission_error"), failover.Auth},
		{"region", codedError(403, llm.CodeModelRegionUnavailable), failover.Rejected},
		{"region in capitals", codedError(403, strings.ToUpper(llm.CodeModelRegionUnavailable)), failover.Rejected},
		{"content policy", codedError(403, llm.CodeContentPolicyRefused), failover.RequestRejected},
		{"upstream", codedError(403, llm.CodeUpstreamRefused), failover.RequestRejected},
		{"refusal code on a server error", codedError(500, llm.CodeUpstreamRefused), failover.Provider},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := failover.Classify(fmt.Errorf("send: %w", tt.err)); got != tt.want {
				t.Fatalf("Classify(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestClassifyTextReadsRefusalCodesBeforeTheStatus(t *testing.T) {
	tests := []struct {
		text string
		want failover.Kind
	}{
		{"llm: authentication failed: http 401: authentication_error", failover.Auth},
		{"llm: authentication failed: http 403: " + upgradeRequired, failover.Auth},
		{"failed: " + upgradeRequired, failover.Auth},
		{"llm: http 403: " + llm.CodeModelRegionUnavailable, failover.Rejected},
		{"llm: http 403: " + llm.CodeContentPolicyRefused, failover.RequestRejected},
		{"llm: http 403: " + llm.CodeUpstreamRefused, failover.RequestRejected},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			if got := failover.ClassifyText(tt.text); got != tt.want {
				t.Fatalf("ClassifyText(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

func TestWalkBenchesAModelUnavailableInTheRegion(t *testing.T) {
	ledger := failover.NewLedger(func() time.Time { return time.Unix(1000, 0) })
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
		List:   []string{"commandcode/a", "openai/b"},
		Ledger: ledger,
		Try: func(model string) error {
			if model == "commandcode/a" {
				return codedError(403, llm.CodeModelRegionUnavailable)
			}
			return nil
		},
	})
	if err != nil || model != "openai/b" {
		t.Fatalf("Walk = %q, %v, want openai/b after the region refusal", model, err)
	}
	if ok, reason := ledger.Usable("commandcode/a"); ok || reason != failover.LabelRejectedText {
		t.Fatalf("Usable(commandcode/a) = %v, %q, want benched with %q because the region does not change", ok, reason, failover.LabelRejectedText)
	}
}

func TestWalkKeepsAModelThatRefusedOneRequest(t *testing.T) {
	for _, code := range []string{llm.CodeContentPolicyRefused, llm.CodeUpstreamRefused} {
		t.Run(code, func(t *testing.T) {
			ledger := failover.NewLedger(func() time.Time { return time.Unix(1000, 0) })
			model, err := failover.Walk(t.Context(), failover.WalkOptions{
				List:   []string{"commandcode/a", "openai/b"},
				Ledger: ledger,
				Try: func(model string) error {
					if model == "commandcode/a" {
						return codedError(403, code)
					}
					return nil
				},
			})
			if err != nil || model != "openai/b" {
				t.Fatalf("Walk = %q, %v, want openai/b after the refusal", model, err)
			}
			if ok, reason := ledger.Usable("commandcode/a"); !ok {
				t.Fatalf("commandcode/a benched with %q, want usable for other requests", reason)
			}
		})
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

func TestAQuotaBenchesTheModelAcrossEfforts(t *testing.T) {
	now := time.Unix(0, 0)
	ledger := failover.NewLedger(func() time.Time { return now })
	ledger.Mark("p/m:medium", failover.Quota, time.Hour)
	for _, model := range []string{"p/m:medium", "p/m", "p/m:low"} {
		if ok, reason := ledger.Usable(model); ok || reason != failover.LabelQuotaText {
			t.Fatalf("%s = %v %q, want unusable with %q", model, ok, reason, failover.LabelQuotaText)
		}
	}
	if ok, reason := ledger.Usable("p/other"); !ok {
		t.Fatalf("p/other = %v %q, want usable", ok, reason)
	}
	now = now.Add(time.Hour)
	if ok, reason := ledger.Usable("p/m:low"); !ok {
		t.Fatalf("p/m:low = %v %q, want usable once the quota resets", ok, reason)
	}
}

func TestTwoEffortsOfOneModelShareTheAllowanceState(t *testing.T) {
	now := time.Unix(0, 0)
	ledger := failover.NewLedger(func() time.Time { return now })
	ledger.Mark("p/m:medium", failover.Quota, 89*time.Hour)
	ledger.Mark("p/m:low", failover.RateLimit, time.Minute)
	now = now.Add(time.Minute + time.Second)
	for _, model := range []string{"p/m:medium", "p/m:low"} {
		if ok, reason := ledger.Usable(model); !ok {
			t.Fatalf("%s = %v %q after the later one-minute limit expired, want usable", model, ok, reason)
		}
	}
	ledger.Mark("p/m:medium", failover.Quota, 2*time.Hour)
	now = now.Add(time.Hour)
	for _, model := range []string{"p/m:medium", "p/m:low"} {
		if ok, reason := ledger.Usable(model); ok || reason != failover.LabelQuotaText {
			t.Fatalf("%s = %v %q an hour into the quota, want unusable with %q", model, ok, reason, failover.LabelQuotaText)
		}
	}
}

func TestAnAgyQuotaBenchesTheModelAcrossEfforts(t *testing.T) {
	now := time.Unix(0, 0)
	ledger := failover.NewLedger(func() time.Time { return now })
	ledger.Mark("antigravity/gemini-4-neon-high", failover.RateLimit, time.Hour)
	if ok, reason := ledger.Usable("antigravity/gemini-4-neon-low"); ok || reason != failover.LabelRateLimitText {
		t.Fatalf("antigravity/gemini-4-neon-low = %v %q, want unusable with %q", ok, reason, failover.LabelRateLimitText)
	}
	if ok, reason := ledger.Usable("antigravity/gemini-4-carbon-low"); !ok {
		t.Fatalf("antigravity/gemini-4-carbon-low = %v %q, want usable", ok, reason)
	}
}

func TestANonQuotaFailureBenchesOnlyTheExactModel(t *testing.T) {
	now := time.Unix(0, 0)
	ledger := failover.NewLedger(func() time.Time { return now })
	ledger.Mark("p/m:medium", failover.Provider, 0)
	if ok, reason := ledger.Usable("p/m:medium"); ok || reason != failover.LabelProviderText {
		t.Fatalf("p/m:medium = %v %q, want unusable with %q", ok, reason, failover.LabelProviderText)
	}
	if ok, reason := ledger.Usable("p/m:low"); !ok {
		t.Fatalf("p/m:low = %v %q, want usable after a provider failure on p/m:medium", ok, reason)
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

func TestWalkRecordsFailoverToTheNextCandidate(t *testing.T) {
	rec := &testkit.MetricsRecorder{}
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
		Slot:    "execute",
		List:    []string{"openai/a", "anthropic/claude", "openai/c"},
		Metrics: rec,
		Try: func(model string) error {
			if model == "openai/a" {
				return &llm.HTTPError{Status: 429}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if model != "anthropic/claude" {
		t.Fatalf("model = %q, want anthropic/claude", model)
	}
	records := rec.FailoverRecords()
	if len(records) != 1 {
		t.Fatalf("failover records = %d, want 1", len(records))
	}
	want := metrics.FailoverRecord{
		FromProvider: "openai",
		FromModel:    "a",
		ToProvider:   "anthropic",
		ToModel:      "claude",
		Reason:       "rate limited",
	}
	if records[0] != want {
		t.Fatalf("failover record = %+v, want %+v", records[0], want)
	}
}

func TestWalkDoesNotRecordFailoverWithoutANextCandidate(t *testing.T) {
	rec := &testkit.MetricsRecorder{}
	_, err := failover.Walk(t.Context(), failover.WalkOptions{
		Slot:    "execute",
		List:    []string{"openai/a"},
		Metrics: rec,
		Try:     func(string) error { return &llm.HTTPError{Status: 503} },
	})
	var exhausted *failover.ExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("err = %v, want ExhaustedError", err)
	}
	if records := rec.FailoverRecords(); len(records) != 0 {
		t.Fatalf("failover records = %+v, want none when no model follows", records)
	}
}

func TestWalkRecordsSkippedModelFailover(t *testing.T) {
	now := time.Unix(1000, 0)
	ledger := failover.NewLedger(func() time.Time { return now })
	ledger.Mark("openai/a", failover.NoKey, 0)
	rec := &testkit.MetricsRecorder{}
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
		Slot:    "plan",
		List:    []string{"openai/a", "openai/b"},
		Ledger:  ledger,
		Metrics: rec,
		Try:     func(string) error { return nil },
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if model != "openai/b" {
		t.Fatalf("model = %q, want openai/b", model)
	}
	records := rec.FailoverRecords()
	if len(records) != 1 {
		t.Fatalf("failover records = %d, want 1", len(records))
	}
	if records[0].FromModel != "a" || records[0].ToModel != "b" || records[0].Reason != "no API key" {
		t.Fatalf("failover record = %+v, want the skip reason and both models", records[0])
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

func TestWalkExhaustionNamesEveryFailedAccount(t *testing.T) {
	accountsErr := &failover.AccountsExhaustedError{
		Provider: "openai",
		Failures: []failover.AccountFailure{
			{Account: "default", Reason: "rate limited"},
			{Account: "work", Reason: "no API key"},
		},
		Last: llm.ErrNoKey,
	}
	_, err := failover.Walk(t.Context(), failover.WalkOptions{
		Slot: "execute",
		List: []string{"openai/a"},
		Try:  func(string) error { return accountsErr },
	})
	var exhausted *failover.ExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("err = %v, want ExhaustedError", err)
	}
	want := []failover.Attempt{{Model: "openai/a", Reason: accountsErr.Error()}}
	if fmt.Sprint(exhausted.Attempts) != fmt.Sprint(want) {
		t.Fatalf("Attempts = %v, want %v", exhausted.Attempts, want)
	}
}

func TestWalkKeepsTheMetricReasonForExhaustedAccounts(t *testing.T) {
	accountsErr := &failover.AccountsExhaustedError{
		Provider: "openai",
		Failures: []failover.AccountFailure{
			{Account: "default", Reason: "rate limited"},
			{Account: "work", Reason: "rate limited"},
		},
		Last: &llm.HTTPError{Status: 429},
	}
	rec := &testkit.MetricsRecorder{}
	model, err := failover.Walk(t.Context(), failover.WalkOptions{
		Slot:    "execute",
		List:    []string{"openai/a", "openai/b"},
		Metrics: rec,
		Try: func(model string) error {
			if model == "openai/a" {
				return accountsErr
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
	records := rec.FailoverRecords()
	if len(records) != 1 || records[0].Reason != "rate limited" {
		t.Fatalf("failover records = %+v, want one with the rate limited reason", records)
	}
}

var (
	piListed = []spec.Model{
		{Provider: "zai", ID: "glm-5.4", Name: "GLM-5.4"},
		{Provider: "ollama-cloud", ID: "mimo-v2.6-flash", Name: "Mimo"},
		{Provider: "anthropic", ID: "claude-sonnet-5-5", Name: "Sonnet"},
	}
	agyListed = []spec.Model{
		{Provider: spec.DriverProvider, ID: "gemini-4-hydrogen-low", Name: "Gemini 4 Hydrogen (Low)"},
		{Provider: spec.DriverProvider, ID: "gemini-4-carbon-medium", Name: "Gemini 4 Carbon (Medium)"},
	}
	full = failover.NewModelSet(piListed, nil, agyListed, nil)
)

func wantStrings(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func wantMissing(t *testing.T, missing *failover.MissingModels, text string) {
	t.Helper()
	if missing == nil || missing.Error() != text {
		t.Fatalf("missing = %v, want %q", missing, text)
	}
}

func TestNewSetKeepsWorkerOrderAndKeysAntigravity(t *testing.T) {
	workerModels := []spec.Model{
		{Provider: "anthropic", ID: "claude"},
		{Provider: "zai", ID: "glm"},
		{Provider: "", ID: "orphan"},
		{Provider: "ollama-cloud", ID: ""},
		{Provider: "opencode-go", ID: "mimo"},
	}
	agy := []spec.Model{
		{Provider: "something-else", ID: "gemini-x"},
		{ID: ""},
		{Provider: "antigravity", ID: "gemini-y"},
	}
	set := failover.NewModelSet(workerModels, nil, agy, nil)
	wantStrings(t, set.WorkerKeys(), "anthropic/claude", "zai/glm", "opencode-go/mimo")
	wantStrings(t, set.AgyKeys(), "antigravity/gemini-x", "antigravity/gemini-y")
	wantStrings(t, set.AgyIDs(), "gemini-x", "gemini-y")
	if !set.WorkerListed("zai/glm") || !set.WorkerListed("anthropic/claude") || set.WorkerListed("antigravity/gemini-x") || set.WorkerListed("orphan") {
		t.Fatalf("WorkerListed mismatch: %q", set.WorkerKeys())
	}
	variants := failover.NewModelSet(nil, nil, []spec.Model{{Provider: "antigravity", ID: "gemini-4-neon", Efforts: []string{"high"}}}, nil)
	if model, err := variants.Resolve("antigravity/gemini-4-neon-high"); err != nil || model.ID != "gemini-4-neon-high" {
		t.Fatalf("Resolve(effort variant) = %+v, %v; want the variant id kept", model, err)
	}
	if _, err := variants.Resolve("gemini-4-neon-low"); !errors.Is(err, failover.ErrModelNotListed) {
		t.Fatalf("Resolve(unlisted effort) = %v, want not listed", err)
	}
	if got := full.Worker[0].Name; got != "GLM-5.4" {
		t.Fatalf("the harness entry must keep its name: %+v", full.Worker[0])
	}

	unreadable := failover.NewModelSet(workerModels, errors.New("offline"), agy, errors.New("no agy"))
	if len(unreadable.Worker) != 0 || len(unreadable.Agy) != 0 || unreadable.WorkerErr == nil || unreadable.AgyErr == nil {
		t.Fatalf("an unreadable inventory counts as empty and keeps its error: %+v", unreadable)
	}
}

func TestResolveReportsMissingAndAmbiguousModels(t *testing.T) {
	listing := "Available: Worker models zai/glm-5.4, ollama-cloud/mimo-v2.6-flash, or anthropic/claude-sonnet-5-5; Antigravity models gemini-4-hydrogen-low or gemini-4-carbon-medium."
	_, err := full.Resolve("zai/nope")
	if err == nil || !errors.Is(err, failover.ErrModelNotListed) || err.Error() != `model "zai/nope" is not an available model. `+listing {
		t.Fatalf("Resolve(unlisted key) = %v", err)
	}
	if _, err = full.Resolve("GLM-5.4"); err == nil || !errors.Is(err, failover.ErrModelNotListed) {
		t.Fatalf("a display name is not a model id: %v", err)
	}
	_, err = full.Resolve("   ")
	if err == nil || !errors.Is(err, failover.ErrModelNotListed) || err.Error() != `model "" is not an available model. `+listing {
		t.Fatalf("Resolve(blank) = %v", err)
	}

	shared := failover.NewModelSet(
		[]spec.Model{{Provider: "local-provider", ID: "shared"}, {Provider: "zai", ID: "glm"}},
		nil,
		[]spec.Model{{Provider: "antigravity", ID: "shared"}},
		nil,
	)
	_, err = shared.Resolve("shared")
	if err == nil || !errors.Is(err, failover.ErrAmbiguous) || err.Error() != `model "shared" matches several available models; name it as provider/id: local-provider/shared or antigravity/shared` {
		t.Fatalf("Resolve(ambiguous) = %v", err)
	}
	if model, err := shared.Resolve("antigravity/shared"); err != nil || model.Key() != "antigravity/shared" {
		t.Fatalf("the key form must disambiguate: (%+v, %v)", model, err)
	}
	if model, err := shared.Resolve("local-provider/shared"); err != nil || model.Key() != "local-provider/shared" {
		t.Fatalf("the worker key form must disambiguate: (%+v, %v)", model, err)
	}
}

func TestListingNamesUnreadableAndEmptyInventories(t *testing.T) {
	set := failover.ModelSet{WorkerErr: errors.New("registry offline"), AgyErr: errors.New("agy models: exited with code 1: not signed in")}
	want := "Available: Worker models: unavailable (registry offline); Antigravity models: unavailable (agy models: exited with code 1: not signed in)."
	if got := set.Listing(); got != want {
		t.Fatalf("Listing = %q\nwant %q", got, want)
	}
	empty := failover.NewModelSet(nil, nil, nil, nil)
	want = "Available: Worker models: none (" + failover.InventoryWorkerHint + "); Antigravity models: none (sign in to the agy CLI)."
	if got := empty.Listing(); got != want {
		t.Fatalf("Listing(empty) = %q\nwant %q", got, want)
	}
	if _, err := empty.Resolve("zai/glm"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("an empty inventory must name both hints: %v", err)
	}

	many := make([]spec.Model, 0, 45)
	for i := range 45 {
		many = append(many, spec.Model{Provider: "p", ID: fmt.Sprintf("m%c%c", 'a'+i%26, 'a'+i/26)})
	}
	got := failover.NewModelSet(many, nil, nil, nil).Listing()
	if !strings.HasPrefix(got, "Available: Worker models p/maa, p/mba, p/mca,") || !strings.HasSuffix(got, " or p/mnb and 5 more; Antigravity models: none (sign in to the agy CLI).") || strings.Contains(got, "p/mob") {
		t.Fatalf("a long inventory must be capped at 40 entries: %q", got)
	}
	two := failover.NewModelSet(piListed[:1], nil, agyListed[:1], nil)
	if got := two.Listing(); got != "Available: Worker models zai/glm-5.4; Antigravity models gemini-4-hydrogen-low." {
		t.Fatalf("Listing(single entries) = %q", got)
	}
}

func TestImplementerCandidatesChain(t *testing.T) {
	keys, missing := full.Candidates(spec.Implementer, nil)
	if missing != nil {
		t.Fatalf("without preferences: %v", missing)
	}
	wantStrings(t, keys, "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "anthropic/claude-sonnet-5-5")

	keys, missing = full.Candidates(spec.Implementer, []string{"anthropic/claude-sonnet-5-5", "antigravity/gemini-4-carbon-medium", "ollama-cloud/mimo-v2.6-flash"})
	if missing != nil {
		t.Fatalf("with preferences: %v", missing)
	}
	wantStrings(t, keys, "anthropic/claude-sonnet-5-5", "antigravity/gemini-4-carbon-medium", "ollama-cloud/mimo-v2.6-flash")

	keys, missing = full.Candidates(spec.Implementer, []string{"zai/gone", "antigravity/gemini-9-ogre-low"})
	if keys != nil {
		t.Fatalf("stale preferences must not be substituted: %q", keys)
	}
	wantMissing(t, missing, "Neither inventory lists none of the configured implementer models (zai/gone or antigravity/gemini-9-ogre-low); update workflow-models.json or make them available")

	unreadable := failover.NewModelSet(piListed, nil, nil, errors.New("agy: not found"))
	keys, missing = unreadable.Candidates(spec.Implementer, []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4"})
	wantStrings(t, keys, "zai/glm-5.4")
	if missing != nil {
		t.Fatalf("a readable inventory with a listed preference is enough: %v", missing)
	}
	if notes := unreadable.Unavailable(); len(notes) != 1 || notes[0] != "The agy CLI could not list its models: agy: not found" {
		t.Fatalf("Unavailable = %q", notes)
	}
	_, missing = unreadable.Candidates(spec.Implementer, []string{"antigravity/gemini-4-carbon-medium"})
	wantMissing(t, missing, "Neither inventory lists none of the configured implementer models (antigravity/gemini-4-carbon-medium); The agy CLI: agy: not found; update workflow-models.json or make them available")

	keys, missing = failover.NewModelSet(piListed, nil, nil, errors.New("agy: not found")).Candidates(spec.Implementer, nil)
	wantStrings(t, keys, "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "anthropic/claude-sonnet-5-5")
	if missing != nil {
		t.Fatalf("one readable inventory still gives a chain: %v", missing)
	}
	_, missing = failover.NewModelSet(nil, nil, nil, errors.New("agy: not found")).Candidates(spec.Implementer, nil)
	wantMissing(t, missing, "Neither inventory could not list the implementer models: The agy CLI: agy: not found; The workflow worker lists none")
	_, missing = failover.NewModelSet(nil, errors.New("no worker here"), nil, errors.New("agy: not found")).Candidates(spec.Implementer, nil)
	wantMissing(t, missing, "Neither inventory could not list the implementer models: The agy CLI: agy: not found; The workflow worker: no worker here")
	_, missing = failover.NewModelSet(nil, nil, nil, nil).Candidates(spec.Implementer, nil)
	wantMissing(t, missing, "Neither inventory lists no implementer models; "+failover.InventoryNeitherHint)
	if notes := full.Unavailable(); notes != nil {
		t.Fatalf("readable inventories add no note: %q", notes)
	}
	if notes := failover.NewModelSet(nil, errors.New("a"), nil, errors.New("b")).Unavailable(); len(notes) != 2 || notes[0] != "The workflow worker could not list its models: a" || notes[1] != "The agy CLI could not list its models: b" {
		t.Fatalf("Unavailable = %q", notes)
	}
}

func TestKeysForProviderAndAllKeysAreUniform(t *testing.T) {
	set := failover.NewModelSet(
		[]spec.Model{
			{Provider: "zai", ID: "glm-5.4"},
			{Provider: "claude-agent", ID: "sonnet"},
			{Provider: "zai", ID: "glm-5.4"},
		},
		nil,
		[]spec.Model{{ID: "gemini-4-hydrogen-low"}, {ID: "gemini-4-carbon-medium"}},
		nil,
	)
	wantStrings(t, set.AllKeys(),
		"zai/glm-5.4", "claude-agent/sonnet", "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium")
	wantStrings(t, set.KeysForProvider("zai"), "zai/glm-5.4")
	wantStrings(t, set.KeysForProvider("claude-agent"), "claude-agent/sonnet")
	wantStrings(t, set.KeysForProvider("antigravity"), "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium")
	if got := set.KeysForProvider("missing"); got != nil {
		t.Fatalf("an unknown provider has no keys: %q", got)
	}
	if got := set.KeysForProvider("  "); got != nil {
		t.Fatalf("a blank provider has no keys: %q", got)
	}

	// Bare ids in either inventory are addressed as antigravity models.
	bare := failover.NewModelSet([]spec.Model{{Provider: "", ID: "gemini-bare"}}, nil, []spec.Model{{ID: "gemini-listed"}}, nil)
	wantStrings(t, bare.KeysForProvider("antigravity"), "antigravity/gemini-listed")
	wantStrings(t, bare.AllKeys(), "antigravity/gemini-listed")

	// An unreadable inventory contributes nothing.
	unreadable := failover.NewModelSet(piListed, errors.New("offline"), agyListed, nil)
	wantStrings(t, unreadable.AllKeys(), "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium")
	if got := unreadable.KeysForProvider("zai"); got != nil {
		t.Fatalf("an unreadable inventory has no keys: %q", got)
	}
	if keys := full.KeysForProvider("ollama-cloud"); !slices.Equal(keys, []string{"ollama-cloud/mimo-v2.6-flash"}) {
		t.Fatalf("KeysForProvider(ollama-cloud) = %q", keys)
	}
}

func TestApplyNeverBringsBackUnlistedModels(t *testing.T) {
	keys, stale := spec.ApplyModelPrefs([]string{"zai/gone", "ollama-cloud/mimo-v2.6-flash"}, []string{"ollama-cloud/mimo-v2.6-flash", "anthropic/claude-sonnet-5-5"})
	wantStrings(t, keys, "ollama-cloud/mimo-v2.6-flash")
	wantStrings(t, stale, "zai/gone")
	if keys, stale = spec.ApplyModelPrefs(nil, []string{"a", "b"}); len(keys) != 2 || stale != nil {
		t.Fatalf("without preferences the inventory order is kept: %q %q", keys, stale)
	}
	keys[0] = "changed"
	if full.WorkerKeys()[0] != "zai/glm-5.4" {
		t.Fatal("Apply must copy the inventory")
	}
}

func TestAPIRunnableNeedsProviderAndKey(t *testing.T) {
	runnable := failover.APIRunnable(t.Context(), spec.ModelConfig{}, testkit.Keys{"zai": "key"})
	if ok, reason := runnable("zai/glm-5"); !ok || reason != "" {
		t.Fatalf("a keyed model is not runnable: %v %q", ok, reason)
	}
	ok, reason := runnable("ollama-cloud/glm-5")
	if ok || reason != "no API key (Settings → Providers → Ollama Cloud)" {
		t.Fatalf("a keyless model = %v %q", ok, reason)
	}
	for _, model := range []string{"antigravity/gemini-x", "zai/*", "zai"} {
		if ok, _ := runnable(model); ok {
			t.Fatalf("%q must not be runnable", model)
		}
	}
}

func TestAPIRunnableRejectsUnknownExcludedAndURLlessProviders(t *testing.T) {
	cfg := spec.ModelConfig{
		Providers:        map[string]spec.Provider{"local": {}},
		ExcludeProviders: []string{"zai"},
	}
	runnable := failover.APIRunnable(t.Context(), cfg, testkit.Keys{"zai": "key", "local": "key", "nobody": "key"})
	cases := []struct {
		model string
		want  string
	}{
		{"zai/glm-5", "provider excluded (Settings → Providers → Z.ai)"},
		{"local/model", "no base URL (Settings → Providers → Local)"},
		{"nobody/model", "unknown provider (Settings → Providers → Nobody)"},
	}
	for _, tc := range cases {
		if ok, reason := runnable(tc.model); ok || reason != tc.want {
			t.Fatalf("%s = %v %q, want %q", tc.model, ok, reason, tc.want)
		}
	}
}

func TestProviderLabel(t *testing.T) {
	cases := map[string]string{
		"ollama-cloud": "Ollama Cloud",
		"zai":          "Z.ai",
		"open_code-go": "Open Code Go",
		"antigravity":  "Antigravity",
		"":             "",
	}
	for name, want := range cases {
		if got := failover.ProviderLabel(name); got != want {
			t.Fatalf("ProviderLabel(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestAPIRunnableRejectsNonAPITransportKinds(t *testing.T) {
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{
		"claude-agent": {Kind: spec.ProviderKindACP, Command: "claude-code-acp"},
		"other-agy":    {Kind: spec.ProviderKindAntigravity, Command: "agy"},
	}}
	keys := testkit.Keys{"claude-agent": "key", "other-agy": "key", "zai": "key"}
	runnable := failover.APIRunnable(t.Context(), cfg, keys)
	for _, model := range []string{"claude-agent/sonnet", "other-agy/gemini-x"} {
		if ok, reason := runnable(model); ok || reason != "not an api model" {
			t.Fatalf("%s = %v %q, want a non-api rejection", model, ok, reason)
		}
	}
	// A provider that declares the API transport explicitly is still API.
	explicit := spec.ModelConfig{Providers: map[string]spec.Provider{
		"gateway": {Kind: spec.ProviderKindAPI, BaseURL: "https://gateway.test/v1"},
	}}
	if ok, reason := failover.APIRunnable(t.Context(), explicit, keys)("gateway/model"); ok {
		t.Fatalf("an api provider without a key must not be runnable: %q", reason)
	}
	withKey := testkit.Keys{"gateway": "key"}
	if ok, reason := failover.APIRunnable(t.Context(), explicit, withKey)("gateway/model"); !ok {
		t.Fatalf("an explicit api provider with a key must be runnable: %q", reason)
	}
}

func TestAnAgyUsageLimitIsAQuotaFailureThatSaysWhenItResets(t *testing.T) {
	notice := "⚠ 5-hour third-party usage limit reached. Switch to Gemini models or wait for your limit to reset. Resets in 4h20m21s."
	if got := failover.ClassifyText(notice); got != failover.Quota {
		t.Fatalf("kind = %v, want quota", got)
	}
	if !failover.QuotaFailure(notice) {
		t.Fatal("not a quota failure")
	}
}

func TestTheWalkBenchesAModelUntilItsLimitResets(t *testing.T) {
	now := time.Unix(0, 0)
	ledger := failover.NewLedger(func() time.Time { return now })
	_, err := failover.Walk(context.Background(), failover.WalkOptions{
		List:   []string{"a", "b"},
		Ledger: ledger,
		Try: func(model string) error {
			if model == "a" {
				return errors.New("usage limit reached. Resets in 2h")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if !ledger.Dead("a") {
		t.Fatal("a is usable an hour into a two-hour limit")
	}
	now = now.Add(time.Hour + time.Second)
	if ledger.Dead("a") {
		t.Fatal("a is still benched after its limit reset")
	}
}

func TestWeeklyLimitSkipsFurtherAttemptsUntilProbe(t *testing.T) {
	for _, delay := range []time.Duration{0, 2 * time.Hour} {
		now := time.Unix(0, 0)
		ledger := failover.NewLedger(func() time.Time { return now })
		attempts := 0
		options := failover.WalkOptions{List: []string{"limited", "fallback"}, Ledger: ledger, Try: func(model string) error {
			if model == "limited" {
				attempts++
				return &llm.HTTPError{Status: 429, Body: "weekly usage limit reached", RetryAfter: delay}
			}
			return nil
		}}
		for range 2 {
			model, err := failover.Walk(t.Context(), options)
			if err != nil || model != "fallback" {
				t.Fatalf("model=%q err=%v", model, err)
			}
			now = now.Add(10 * time.Minute)
		}
		if attempts != 1 {
			t.Fatalf("attempts=%d", attempts)
		}
		now = time.Unix(0, 0).Add(max(time.Hour, delay))
		if ledger.Dead("limited") {
			t.Fatal("model still unavailable at probe time")
		}
	}
}

func TestAUsedUpAllowanceIsProbedHourlyEvenAsText(t *testing.T) {
	err := failover.With(failover.Quota, errors.New(`failed: llm: http 429: {"error":{"message":"you have reached your weekly usage limit"}}`))
	if got := failover.Cooldown(err, failover.Quota); got != time.Hour {
		t.Fatalf("cooldown = %v, want an hour", got)
	}
	if got := failover.Cooldown(errors.New("rate limited"), failover.RateLimit); got != 0 {
		t.Fatalf("cooldown of a burst limit = %v, want the ledger default", got)
	}
}

func TestARunawayReplyMovesOnToTheNextModel(t *testing.T) {
	if got := failover.Classify(fmt.Errorf("review: %w", llm.ErrResponseTooLarge)); got != failover.Provider {
		t.Fatalf("classify = %v, want provider", got)
	}
	if got := failover.ClassifyText("failed: " + llm.ErrResponseTooLarge.Error()); got != failover.Provider {
		t.Fatalf("classify text = %v, want provider", got)
	}
}

func BenchmarkLedgerUsable(b *testing.B) {
	ledger := failover.NewLedger(func() time.Time { return time.Unix(0, 0) })
	ledger.Mark("p/m:medium", failover.Quota, time.Hour)
	for _, tc := range []struct {
		name  string
		model string
	}{
		{"marked", "p/m:medium"},
		{"allowance", "p/m"},
		{"unmarked", "p/other"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				ledger.Usable(tc.model)
			}
		})
	}
}

func TestExhaustedAllowancesKeepTheirCooldownAcrossWorkerBoundaries(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want time.Duration
	}{
		{&llm.HTTPError{Status: 402}, time.Hour},
		{&llm.HTTPError{Status: 402, RetryAfter: 7 * time.Minute}, 7 * time.Minute},
		{&llm.HTTPError{Status: 429, Body: "insufficient balance"}, time.Hour},
		{errors.New("llm: http 402"), time.Hour},
		{errors.New("insufficient balance"), time.Hour},
		{errors.New("insufficient_quota"), time.Hour},
		{errors.New("weekly limit reached"), time.Hour},
		{errors.New("weekly usage limit reached. Resets in 29m"), 29 * time.Minute},
	} {
		kind := failover.Classify(tc.err)
		if kind != failover.Quota || !failover.QuotaFailure(tc.err.Error()) || failover.Cooldown(tc.err, kind) != tc.want {
			t.Errorf("%v: kind %v, cooldown %v, want quota and %v", tc.err, kind, failover.Cooldown(tc.err, kind), tc.want)
		}
	}
	if err := errors.New("rate_limit_error"); failover.Classify(err) != failover.RateLimit || failover.Cooldown(err, failover.RateLimit) != 0 {
		t.Error("a burst limit should use the short cooldown")
	}
}
