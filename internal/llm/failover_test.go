package llm_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"os"
	"slices"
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
	full = llm.NewModelSet(piListed, nil, agyListed, nil)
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

func wantMissing(t *testing.T, missing *llm.MissingModels, text string) {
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
	set := llm.NewModelSet(workerModels, nil, agy, nil)
	wantStrings(t, set.WorkerKeys(), "anthropic/claude", "zai/glm", "opencode-go/mimo")
	wantStrings(t, set.AgyKeys(), "antigravity/gemini-x", "antigravity/gemini-y")
	wantStrings(t, set.AgyIDs(), "gemini-x", "gemini-y")
	if !set.WorkerListed("zai/glm") || !set.WorkerListed("anthropic/claude") || set.WorkerListed("antigravity/gemini-x") || set.WorkerListed("orphan") {
		t.Fatalf("WorkerListed mismatch: %q", set.WorkerKeys())
	}
	if !set.AgyListed("gemini-x") || !set.AgyListed("antigravity/gemini-y") || set.AgyListed("zai/glm") || set.AgyListed("") {
		t.Fatalf("AgyListed mismatch: %q", set.AgyKeys())
	}
	if got := full.Worker[0].Name; got != "GLM-5.4" {
		t.Fatalf("the harness entry must keep its name: %+v", full.Worker[0])
	}

	unreadable := llm.NewModelSet(workerModels, errors.New("offline"), agy, errors.New("no agy"))
	if len(unreadable.Worker) != 0 || len(unreadable.Agy) != 0 || unreadable.WorkerErr == nil || unreadable.AgyErr == nil {
		t.Fatalf("an unreadable inventory counts as empty and keeps its error: %+v", unreadable)
	}
}

func TestResolveFindsKeysAndUniqueBareIds(t *testing.T) {
	model, err := full.Resolve("ollama-cloud/mimo-v2.6-flash")
	if err != nil || model != piListed[1] {
		t.Fatalf("Resolve(worker key) = (%+v, %v)", model, err)
	}
	model, err = full.Resolve("  antigravity/gemini-4-carbon-medium ")
	if err != nil || model.Key() != "antigravity/gemini-4-carbon-medium" || model.Name != "Gemini 4 Carbon (Medium)" {
		t.Fatalf("Resolve(agy key) = (%+v, %v)", model, err)
	}
	model, err = full.Resolve("gemini-4-carbon-medium")
	if err != nil || model.Key() != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("Resolve(bare agy id) = (%+v, %v)", model, err)
	}
	model, err = full.Resolve("claude-sonnet-5-5")
	if err != nil || model.Key() != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("Resolve(bare worker id unique across inventories) = (%+v, %v)", model, err)
	}
	slashes := llm.NewModelSet([]spec.Model{{Provider: "openrouter", ID: "anthropic/claude-3.5-sonnet"}}, nil, nil, nil)
	if model, err = slashes.Resolve("openrouter/anthropic/claude-3.5-sonnet"); err != nil || model.ID != "anthropic/claude-3.5-sonnet" {
		t.Fatalf("Resolve must split the key on the first slash: (%+v, %v)", model, err)
	}
}

func TestResolveReportsMissingAndAmbiguousModels(t *testing.T) {
	listing := "Available: Worker models zai/glm-5.4, ollama-cloud/mimo-v2.6-flash, or anthropic/claude-sonnet-5-5; Antigravity models gemini-4-hydrogen-low or gemini-4-carbon-medium."
	_, err := full.Resolve("zai/nope")
	if err == nil || !errors.Is(err, llm.ErrModelNotListed) || err.Error() != `model "zai/nope" is not an available model. `+listing {
		t.Fatalf("Resolve(unlisted key) = %v", err)
	}
	if _, err = full.Resolve("GLM-5.4"); err == nil || !errors.Is(err, llm.ErrModelNotListed) {
		t.Fatalf("a display name is not a model id: %v", err)
	}
	_, err = full.Resolve("   ")
	if err == nil || !errors.Is(err, llm.ErrModelNotListed) || err.Error() != `model "" is not an available model. `+listing {
		t.Fatalf("Resolve(blank) = %v", err)
	}

	shared := llm.NewModelSet(
		[]spec.Model{{Provider: "local-provider", ID: "shared"}, {Provider: "zai", ID: "glm"}},
		nil,
		[]spec.Model{{Provider: "antigravity", ID: "shared"}},
		nil,
	)
	_, err = shared.Resolve("shared")
	if err == nil || !errors.Is(err, llm.ErrAmbiguous) || err.Error() != `model "shared" matches several available models; name it as provider/id: local-provider/shared or antigravity/shared` {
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
	set := llm.ModelSet{WorkerErr: errors.New("registry offline"), AgyErr: errors.New("agy models: exited with code 1: not signed in")}
	want := "Available: Worker models: unavailable (registry offline); Antigravity models: unavailable (agy models: exited with code 1: not signed in)."
	if got := set.Listing(); got != want {
		t.Fatalf("Listing = %q\nwant %q", got, want)
	}
	empty := llm.NewModelSet(nil, nil, nil, nil)
	want = "Available: Worker models: none (" + llm.InventoryWorkerHint + "); Antigravity models: none (sign in to the agy CLI)."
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
	got := llm.NewModelSet(many, nil, nil, nil).Listing()
	if !strings.HasPrefix(got, "Available: Worker models p/maa, p/mba, p/mca,") || !strings.HasSuffix(got, " or p/mnb and 5 more; Antigravity models: none (sign in to the agy CLI).") || strings.Contains(got, "p/mob") {
		t.Fatalf("a long inventory must be capped at 40 entries: %q", got)
	}
	two := llm.NewModelSet(piListed[:1], nil, agyListed[:1], nil)
	if got := two.Listing(); got != "Available: Worker models zai/glm-5.4; Antigravity models gemini-4-hydrogen-low." {
		t.Fatalf("Listing(single entries) = %q", got)
	}
}

func TestWorkerCandidatesFollowPreferencesOrInventory(t *testing.T) {
	keys, missing := full.WorkerCandidates(spec.Scout, nil)
	if missing != nil {
		t.Fatalf("without preferences the inventory is the chain: %v", missing)
	}
	wantStrings(t, keys, "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "anthropic/claude-sonnet-5-5")

	keys, missing = full.WorkerCandidates(spec.Scout, []string{"anthropic/claude-sonnet-5-5", "zai/glm-5.4"})
	if missing != nil {
		t.Fatalf("listed preferences: %v", missing)
	}
	wantStrings(t, keys, "anthropic/claude-sonnet-5-5", "zai/glm-5.4")

	keys, missing = full.WorkerCandidates(spec.Scout, []string{"zai/gone", "ollama-cloud/mimo-v2.6-flash", "zai/also-gone"})
	wantStrings(t, keys, "ollama-cloud/mimo-v2.6-flash")
	if missing != nil {
		t.Fatalf("one listed preference is enough; the stale ones are not substituted: %v", missing)
	}

	keys, missing = full.WorkerCandidates(spec.Scout, []string{"zai/gone", "zai/also-gone"})
	if keys != nil {
		t.Fatalf("stale preferences must not be substituted: %q", keys)
	}
	wantMissing(t, missing, "The workflow worker lists none of the configured scout models (zai/gone or zai/also-gone); update workflow-models.json or make them available")

	keys, missing = llm.NewModelSet(nil, nil, nil, nil).WorkerCandidates(spec.Reviewer, nil)
	if keys != nil {
		t.Fatalf("an empty inventory has no candidates: %q", keys)
	}
	wantMissing(t, missing, "The workflow worker lists no reviewer models; "+llm.InventoryWorkerHint)

	keys, missing = llm.NewModelSet(piListed, errors.New("registry offline"), nil, nil).WorkerCandidates(spec.Reviewer, []string{"zai/glm-5.4"})
	if keys != nil || missing == nil || missing.Error() != "The workflow worker could not list the reviewer models: registry offline" || missing.Err == nil || missing.Inventory != llm.InventoryWorkerName {
		t.Fatalf("unreadable inventory = (%q, %+v)", keys, missing)
	}
}

func TestAgyCandidatesReturnKeys(t *testing.T) {
	keys, missing := full.AgyCandidates(spec.Reviewer, []string{"gemini-4-carbon-medium", "gemini-4-hydrogen-low"})
	if missing != nil {
		t.Fatalf("listed preferences: %v", missing)
	}
	wantStrings(t, keys, "antigravity/gemini-4-carbon-medium", "antigravity/gemini-4-hydrogen-low")

	keys, _ = full.AgyCandidates(spec.Reviewer, nil)
	wantStrings(t, keys, "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium")

	_, missing = full.AgyCandidates(spec.Reviewer, []string{"gemini-9-ogre-low"})
	wantMissing(t, missing, "The agy CLI lists none of the configured reviewer models (gemini-9-ogre-low); update workflow-models.json or make them available")
	_, missing = llm.NewModelSet(nil, nil, agyListed, errors.New("agy: not found")).AgyCandidates(spec.Reviewer, nil)
	wantMissing(t, missing, "The agy CLI could not list the reviewer models: agy: not found")
}

func TestReviewerChainFromConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(spec.ModelConfigPath(dir), []byte(`{"roles":{"reviewer":["antigravity/gemini-4-carbon-medium","zai/glm-5.4"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := spec.LoadModelConfig(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	keys, missing := full.Candidates(spec.Reviewer, cfg.Chain(spec.Reviewer))
	if missing != nil {
		t.Fatalf("the configured reviewer chain must resolve: %v", missing)
	}
	wantStrings(t, keys, "antigravity/gemini-4-carbon-medium", "zai/glm-5.4")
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

	unreadable := llm.NewModelSet(piListed, nil, nil, errors.New("agy: not found"))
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

	keys, missing = llm.NewModelSet(piListed, nil, nil, errors.New("agy: not found")).Candidates(spec.Implementer, nil)
	wantStrings(t, keys, "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "anthropic/claude-sonnet-5-5")
	if missing != nil {
		t.Fatalf("one readable inventory still gives a chain: %v", missing)
	}
	_, missing = llm.NewModelSet(nil, nil, nil, errors.New("agy: not found")).Candidates(spec.Implementer, nil)
	wantMissing(t, missing, "Neither inventory could not list the implementer models: The agy CLI: agy: not found; The workflow worker lists none")
	_, missing = llm.NewModelSet(nil, errors.New("no worker here"), nil, errors.New("agy: not found")).Candidates(spec.Implementer, nil)
	wantMissing(t, missing, "Neither inventory could not list the implementer models: The agy CLI: agy: not found; The workflow worker: no worker here")
	_, missing = llm.NewModelSet(nil, nil, nil, nil).Candidates(spec.Implementer, nil)
	wantMissing(t, missing, "Neither inventory lists no implementer models; "+llm.InventoryNeitherHint)
	if notes := full.Unavailable(); notes != nil {
		t.Fatalf("readable inventories add no note: %q", notes)
	}
	if notes := llm.NewModelSet(nil, errors.New("a"), nil, errors.New("b")).Unavailable(); len(notes) != 2 || notes[0] != "The workflow worker could not list its models: a" || notes[1] != "The agy CLI could not list its models: b" {
		t.Fatalf("Unavailable = %q", notes)
	}
}

func TestKeysForProviderAndAllKeysAreUniform(t *testing.T) {
	set := llm.NewModelSet(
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
	bare := llm.NewModelSet([]spec.Model{{Provider: "", ID: "gemini-bare"}}, nil, []spec.Model{{ID: "gemini-listed"}}, nil)
	wantStrings(t, bare.KeysForProvider("antigravity"), "antigravity/gemini-listed")
	wantStrings(t, bare.AllKeys(), "antigravity/gemini-listed")

	// An unreadable inventory contributes nothing.
	unreadable := llm.NewModelSet(piListed, errors.New("offline"), agyListed, nil)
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

type stubKeys map[string]string

func (s stubKeys) APIKey(_ context.Context, provider string) (string, error) {
	if key := s[provider]; key != "" {
		return key, nil
	}
	return "", fmt.Errorf("%w: %s", llm.ErrNoKey, provider)
}

func TestAPIRunnableNeedsProviderAndKey(t *testing.T) {
	runnable := llm.APIRunnable(t.Context(), spec.ModelConfig{}, stubKeys{"zai": "key"})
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
	runnable := llm.APIRunnable(t.Context(), cfg, stubKeys{"zai": "key", "local": "key", "nobody": "key"})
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

func TestAPIRunnableAcceptsBuiltinProviders(t *testing.T) {
	runnable := llm.APIRunnable(t.Context(), spec.ModelConfig{}, stubKeys{"ollama-cloud": "key"})
	if ok, reason := runnable("ollama-cloud/deepseek-v4.1-flash:1017"); !ok {
		t.Fatalf("builtin provider not runnable: %q", reason)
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
		if got := llm.ProviderLabel(name); got != want {
			t.Fatalf("ProviderLabel(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestAPIRunnableRejectsNonAPITransportKinds(t *testing.T) {
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{
		"claude-agent": {Kind: spec.ProviderKindACP, Command: "claude-code-acp"},
		"other-agy":    {Kind: spec.ProviderKindAntigravity, Command: "agy"},
	}}
	keys := stubKeys{"claude-agent": "key", "other-agy": "key", "zai": "key"}
	runnable := llm.APIRunnable(t.Context(), cfg, keys)
	for _, model := range []string{"claude-agent/sonnet", "other-agy/gemini-x"} {
		if ok, reason := runnable(model); ok || reason != "not an api model" {
			t.Fatalf("%s = %v %q, want a non-api rejection", model, ok, reason)
		}
	}
	// A provider that declares the API transport explicitly is still API.
	explicit := spec.ModelConfig{Providers: map[string]spec.Provider{
		"gateway": {Kind: spec.ProviderKindAPI, BaseURL: "https://gateway.test/v1"},
	}}
	if ok, reason := llm.APIRunnable(t.Context(), explicit, keys)("gateway/model"); ok {
		t.Fatalf("an api provider without a key must not be runnable: %q", reason)
	}
	withKey := stubKeys{"gateway": "key"}
	if ok, reason := llm.APIRunnable(t.Context(), explicit, withKey)("gateway/model"); !ok {
		t.Fatalf("an explicit api provider with a key must be runnable: %q", reason)
	}
}
