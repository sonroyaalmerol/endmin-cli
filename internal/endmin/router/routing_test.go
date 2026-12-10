package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func pickImplementer(
	ctx context.Context,
	cfg modelconfig.Config,
	inv inventory.Set,
	models ports.Models,
	doer availability.Doer,
	endpoints availability.Endpoints,
	skip map[string]bool,
	gemini GeminiCheck,
) (ImplementerChoice, error) {
	return PickImplementerWith(ctx, cfg, inv, models, doer, endpoints, skip, gemini, PickOptions{})
}

var (
	pickerPi = []ports.Model{
		{Provider: "zai", ID: "glm-5.4"},
		{Provider: "ollama-cloud", ID: "kimi-k2.7-code"},
		{Provider: "opencode-go", ID: "deepseek-v4.1-flash"},
	}
	pickerAgy = []ports.Model{{Provider: modelconfig.DriverProvider, ID: "gemini-4-carbon-medium"}}
)

func pickerPrefs() modelconfig.Config {
	return modelconfig.Config{Roles: map[role.Role][]string{
		role.Implementer: {"antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash"},
	}}
}

type doerFunc func(req *http.Request) (*http.Response, error)

func (f doerFunc) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestGuardrails_ImplementersAndPrompt(t *testing.T) {
	if got := availability.ProviderOf("ollama-cloud/kimi-k2.7-code"); got != "ollama-cloud" {
		t.Fatalf("ProviderOf = %q, want ollama-cloud", got)
	}

	brief := ImplementerPrompt("  Fix retry  ", "\n1. edit retry.go\n", " Only step 1 ")
	if !strings.Contains(brief, "Do not commit") {
		t.Fatalf("ImplementerPrompt missing 'Do not commit': %q", brief)
	}
	idxTask := strings.Index(brief, "Fix retry")
	idxPlan := strings.Index(brief, "1. edit retry.go")
	idxInst := strings.Index(brief, "Only step 1")
	if !(idxTask >= 0 && idxTask < idxPlan && idxPlan < idxInst) {
		t.Fatalf("unexpected ordering in brief: task=%d plan=%d inst=%d", idxTask, idxPlan, idxInst)
	}

	wantExact := strings.Join([]string{
		"You are the implementation worker for an autonomous coding workflow. An orchestrator reviews your result.",
		"Implement the plan in this repository: edit files, then run the plan's checks and fix failures you caused. Follow the repository's conventions. Do not commit, push, or switch branches unless the task says so. Do not touch unrelated files or revert changes you did not make.",
		"Task:\nFix retry",
		"Plan:\n1. edit retry.go",
		"Orchestrator instructions (these take precedence for this pass):\nOnly step 1",
		"Make the changes directly: do not write a plan document, ask for approval, or start subagents, background tasks, or timers.",
		"Finish with a concise report (at most 400 words): files changed, checks run with results, deviations from the plan and why, and anything unfinished or uncertain. Do not claim checks you did not run.",
	}, "\n\n")
	if brief != wantExact {
		t.Fatalf("ImplementerPrompt exact mismatch:\ngot:\n%s\nwant:\n%s", brief, wantExact)
	}
}

type pickerEnv struct {
	endpoints availability.Endpoints
	models    ports.Models
	inv       inventory.Set
	doer      availability.Doer
	setZai    func(used float64)
	hitCounts func() map[string]int
}

func newPickerEnv(t *testing.T) *pickerEnv {
	t.Helper()
	var (
		mu       sync.Mutex
		zaiQuota = 0.0
	)
	var (
		hitsMu sync.Mutex
		hits   = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/glm" {
			mu.Lock()
			zq := zaiQuota
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"limits": []any{
						map[string]any{"type": "TOKENS_LIMIT", "percentage": 100 - zq},
					},
				},
			})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	authed := map[string]bool{
		"zai/glm-5.4":                     true,
		"ollama-cloud/kimi-k2.7-code":     true,
		"opencode-go/deepseek-v4.1-flash": true,
	}
	fake := portstest.New(t.TempDir(), t.TempDir())
	fake.FindFn = func(provider, id string) (ports.ModelRef, bool) {
		ref := ports.ModelRef{Provider: provider, ID: id}
		return ref, authed[ref.Key()]
	}
	fake.APIKeyFn = func(context.Context, string) (string, error) {
		return "key", nil
	}
	fake.AvailableFn = func(context.Context) ([]ports.Model, error) {
		return slices.Clone(pickerPi), nil
	}
	return &pickerEnv{
		endpoints: availability.Endpoints{
			GLM:  srv.URL + "/glm",
			Mimo: srv.URL + "/mimo",
			Go:   srv.URL + "/go",
		},
		models: fake,
		inv:    inventory.NewSet(pickerPi, nil, pickerAgy, nil),
		doer: doerFunc(func(req *http.Request) (*http.Response, error) {
			hitsMu.Lock()
			hits[req.URL.Path]++
			hitsMu.Unlock()
			return srv.Client().Do(req)
		}),
		setZai: func(used float64) {
			mu.Lock()
			zaiQuota = used
			mu.Unlock()
		},
		hitCounts: func() map[string]int {
			hitsMu.Lock()
			defer hitsMu.Unlock()
			return maps.Clone(hits)
		},
	}
}

func geminiReady(context.Context) (availability.Availability, error) {
	return availability.Availability{Status: availability.StatusReady, Detail: "80% Gemini quota remaining"}, nil
}

func geminiOut(context.Context) (availability.Availability, error) {
	return availability.Availability{Status: availability.StatusDepleted, Detail: "0% Gemini quota remaining"}, nil
}

func TestGuardrails_pickImplementer(t *testing.T) {
	env := newPickerEnv(t)
	ctx := context.Background()
	cfg := pickerPrefs()

	res, err := pickImplementer(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, geminiReady)
	if err != nil || res.Model != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("pickImplementer(geminiReady) = (%+v, %v), want antigravity/gemini-4-carbon-medium", res, err)
	}

	depleted, err := pickImplementer(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, geminiOut)
	if err != nil {
		t.Fatalf("pickImplementer(depleted) err = %v", err)
	}
	if len(depleted.Notes) == 0 || !strings.HasPrefix(depleted.Notes[0], "antigravity/gemini-4-carbon-medium") {
		t.Fatalf("depleted notes = %v, want first note for antigravity", depleted.Notes)
	}
	if depleted.Model == "zai/glm-5.4" || depleted.Model != "" {
		t.Fatalf("depleted Model = %q, want empty", depleted.Model)
	}
	if !slices.ContainsFunc(depleted.Notes, func(n string) bool { return strings.HasPrefix(n, "zai/glm-5.4") }) {
		t.Fatalf("depleted notes missing zai/glm-5.4: %v", depleted.Notes)
	}

	env.setZai(80)

	fallback, err := pickImplementer(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, geminiOut)
	if err != nil || fallback.Model != "zai/glm-5.4" {
		t.Fatalf("pickImplementer(geminiOut, zai=80) = (%+v, %v), want zai/glm-5.4", fallback, err)
	}

	skipAgy, err := pickImplementer(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, map[string]bool{"antigravity": true}, geminiReady)
	if err != nil || skipAgy.Model != "zai/glm-5.4" {
		t.Fatalf("pickImplementer(skip antigravity) = (%+v, %v), want zai/glm-5.4", skipAgy, err)
	}

	skipAll, err := pickImplementer(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, map[string]bool{
		"antigravity":  true,
		"zai":          true,
		"ollama-cloud": true,
		"opencode-go":  true,
	}, geminiReady)
	if err != nil || skipAll.Model != "" || !slices.Equal(skipAll.Notes, []string{
		"router: skipped this session after a quota failure (antigravity): antigravity/gemini-4-carbon-medium",
		"router: skipped this session after a quota failure (ollama-cloud): ollama-cloud/kimi-k2.7-code",
		"router: skipped this session after a quota failure (opencode-go): opencode-go/deepseek-v4.1-flash",
		"router: skipped this session after a quota failure (zai): zai/glm-5.4",
		DetailEveryProviderSkipped,
	}) {
		t.Fatalf("pickImplementer(skip all) = (%+v, %v), want empty model", skipAll, err)
	}

	nilGemini, err := pickImplementer(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, nil)
	if err != nil || nilGemini.Model != "zai/glm-5.4" {
		t.Fatalf("pickImplementer(nil gemini) = (%+v, %v), want zai/glm-5.4", nilGemini, err)
	}
	if len(nilGemini.Notes) == 0 || nilGemini.Notes[0] != "antigravity/gemini-4-carbon-medium: Gemini quota check unavailable" {
		t.Fatalf("nilGemini notes = %v", nilGemini.Notes)
	}
}

func TestPickImplementerFollowsInventoryWithoutPreferences(t *testing.T) {
	env := newPickerEnv(t)
	ctx := context.Background()
	env.setZai(80)
	res, err := pickImplementer(ctx, modelconfig.Config{}, env.inv, env.models, env.doer, env.endpoints, nil, geminiReady)
	if err != nil || res.Model != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("without preferences every Antigravity model comes first: (%+v, %v)", res, err)
	}
	res, err = pickImplementer(ctx, modelconfig.Config{}, env.inv, env.models, env.doer, env.endpoints, nil, geminiOut)
	if err != nil || res.Model != "zai/glm-5.4" {
		t.Fatalf("then the worker models in the harness's order: (%+v, %v)", res, err)
	}
	agyOnly := inventory.NewSet(nil, nil, pickerAgy, nil)
	res, err = pickImplementer(ctx, modelconfig.Config{}, agyOnly, env.models, env.doer, env.endpoints, map[string]bool{"antigravity": true}, geminiReady)
	if err != nil || res.Model != "" || !slices.Equal(res.Notes, []string{"router: skipped this session after a quota failure (antigravity): antigravity/gemini-4-carbon-medium", DetailEveryProviderSkipped}) {
		t.Fatalf("skipping the only listed provider = (%+v, %v)", res, err)
	}
}

func TestPickImplementerReportsUnreadableInventories(t *testing.T) {
	env := newPickerEnv(t)
	ctx := context.Background()
	env.setZai(80)

	unreadable := inventory.NewSet(pickerPi, nil, nil, errors.New("agy models: exited with code 1: not signed in"))
	res, err := pickImplementer(ctx, pickerPrefs(), unreadable, env.models, env.doer, env.endpoints, nil, geminiReady)
	if err != nil || res.Model != "zai/glm-5.4" {
		t.Fatalf("a listed worker preference still gives an implementer: (%+v, %v)", res, err)
	}
	if !slices.Contains(res.Notes, "The agy CLI could not list its models: agy models: exited with code 1: not signed in") {
		t.Fatalf("the unreadable inventory must be noted, not hidden: %q", res.Notes)
	}

	res, err = pickImplementer(ctx, modelconfig.Config{Roles: map[role.Role][]string{role.Implementer: {"antigravity/gemini-4-carbon-medium"}}}, unreadable, env.models, env.doer, env.endpoints, nil, geminiReady)
	want := "Neither inventory lists none of the configured implementer models (antigravity/gemini-4-carbon-medium); The agy CLI: agy models: exited with code 1: not signed in; update workflow-models.json or make them available"
	if err != nil || res.Model != "" || !slices.Equal(res.Notes, []string{"config: not in inventory (ignored): antigravity/gemini-4-carbon-medium", "config: no ollama-cloud models in implementer chain", "config: no opencode-go models in implementer chain", want}) {
		t.Fatalf("a stale preference and an unreadable inventory = (%+v, %v), want %q", res, err, want)
	}

	res, err = pickImplementer(ctx, modelconfig.Config{Roles: map[role.Role][]string{role.Implementer: {"zai/gone", "opencode-go/gone"}}}, env.inv, env.models, env.doer, env.endpoints, nil, geminiReady)
	want = "Neither inventory lists none of the configured implementer models (zai/gone or opencode-go/gone); update workflow-models.json or make them available"
	if err != nil || res.Model != "" || !slices.Equal(res.Notes, []string{"config: not in inventory (ignored): zai/gone, opencode-go/gone", "config: no antigravity models in implementer chain", "config: no ollama-cloud models in implementer chain", "config: no opencode-go models in implementer chain", want}) {
		t.Fatalf("stale preferences are reported and never substituted: (%+v, %v), want %q", res, err, want)
	}

	nothing := inventory.NewSet(nil, errors.New("registry offline"), nil, nil)
	res, err = pickImplementer(ctx, modelconfig.Config{}, nothing, env.models, env.doer, env.endpoints, nil, geminiReady)
	want = "Neither inventory could not list the implementer models: The agy CLI lists none; The workflow worker: registry offline"
	if err != nil || res.Model != "" || !slices.Equal(res.Notes, []string{want}) {
		t.Fatalf("an inventory that cannot be read blocks with its error: (%+v, %v), want %q", res, err, want)
	}
}

func TestPickImplementerFollowsConfigOrder(t *testing.T) {
	env := newPickerEnv(t)
	ctx := context.Background()
	cfg := pickerPrefs()
	cfg.Roles[role.Implementer] = []string{"zai/glm-5.4", "zai/glm-5.4", "antigravity/gemini-4-carbon-medium", "opencode-go/deepseek-v4.1-flash"}

	env.setZai(80)
	res, err := pickImplementer(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, geminiReady)
	if err != nil || res.Model != "zai/glm-5.4" {
		t.Fatalf("non-Antigravity first with Gemini ready = (%+v, %v), want zai/glm-5.4", res, err)
	}

	env.setZai(0)
	res, err = pickImplementer(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, geminiOut)
	if err != nil || res.Model != "" {
		t.Fatalf("everything depleted = (%+v, %v), want no model", res, err)
	}
	wantPrefixes := []string{"zai/glm-5.4", "antigravity/gemini-4-carbon-medium", "opencode-go/deepseek-v4.1-flash"}
	if len(res.Notes) != len(wantPrefixes)+1 || res.Notes[0] != "config: no ollama-cloud models in implementer chain" {
		t.Fatalf("notes = %q, want %d entries in config order without duplicates", res.Notes, len(wantPrefixes))
	}
	for i, prefix := range wantPrefixes {
		if !strings.HasPrefix(res.Notes[i+1], prefix+": ") {
			t.Fatalf("notes[%d] = %q, want the %s attempt first", i, res.Notes[i], prefix)
		}
	}

	env.setZai(80)
	res, err = pickImplementer(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, geminiOut)
	if err != nil || res.Model != "zai/glm-5.4" {
		t.Fatalf("a depleted Antigravity model is skipped for the next preference: (%+v, %v)", res, err)
	}
}

func rankStub(ranked []string, notes ...string) func(context.Context, string, string, []string) Decision {
	return func(_ context.Context, stage, prompt string, keys []string) Decision {
		decision := Decision{Notes: notes, Source: "stub"}
		for _, key := range ranked {
			decision.Ranked = append(decision.Ranked, Scored{Key: key})
		}
		if stage != "" || prompt != "" {
			decision.Notes = append(decision.Notes, fmt.Sprintf("stub saw %q %q %v", stage, prompt, keys))
		}
		return decision
	}
}

func TestGuardrails_PickImplementerWithRouterOff(t *testing.T) {
	env := newPickerEnv(t)
	ctx := context.Background()
	env.setZai(80)
	for _, gemini := range []GeminiCheck{geminiReady, geminiOut, nil} {
		plain, err := pickImplementer(ctx, pickerPrefs(), env.inv, env.models, env.doer, env.endpoints, nil, gemini)
		if err != nil {
			t.Fatal(err)
		}
		withOpts, err := PickImplementerWith(ctx, pickerPrefs(), env.inv, env.models, env.doer, env.endpoints, nil, gemini, PickOptions{Stage: "execute", Prompt: "Fix it", Demote: map[string]bool{"zai/glm-5.4": true}})
		if err != nil || !reflect.DeepEqual(withOpts, plain) {
			t.Fatalf("without a router func the options must be inert: %+v vs %+v (%v)", withOpts, plain, err)
		}
	}
}

func TestGuardrails_PickImplementerFollowsTheRouter(t *testing.T) {
	env := newPickerEnv(t)
	ctx := context.Background()
	env.setZai(80)
	cfg := pickerPrefs()
	var seen []string
	var seenStage, seenPrompt string
	routerFn := func(_ context.Context, stage, prompt string, keys []string) Decision {
		seenStage, seenPrompt, seen = stage, prompt, keys
		return Decision{
			Source: "stub",
			Notes:  []string{"router[stub]: opencode-go/deepseek-v4.1-flash U=0.90 | zai/glm-5.4 U=0.80"},
			Ranked: []Scored{{Key: "opencode-go/deepseek-v4.1-flash", U: 0.9}, {Key: "ollama-cloud/kimi-k2.7-code", U: 0.7}, {Key: "zai/glm-5.4", U: 0.5}},
		}
	}
	res, err := PickImplementerWith(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, geminiReady, PickOptions{Stage: "execute", Prompt: "Fix the parser", Router: routerFn})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if seenStage != "execute" || seenPrompt != "Fix the parser" || !slices.Equal(seen, cfg.Chain(role.Implementer)) {
		t.Fatalf("router called with %q %q %v", seenStage, seenPrompt, seen)
	}
	if res.Model != "zai/glm-5.4" {
		t.Fatalf("the top-ranked ready model must win: %+v", res)
	}
	if len(res.Notes) != 3 || res.Notes[0] != "router[stub]: opencode-go/deepseek-v4.1-flash U=0.90 | zai/glm-5.4 U=0.80" || !strings.HasPrefix(res.Notes[1], "opencode-go/deepseek-v4.1-flash: ") || !strings.HasPrefix(res.Notes[2], "ollama-cloud/kimi-k2.7-code: ") {
		t.Fatalf("router notes must lead, then the not-ready models in ranked order: %q", res.Notes)
	}

	reversed := PickOptions{Router: rankStub([]string{"opencode-go/deepseek-v4.1-flash", "ollama-cloud/kimi-k2.7-code", "antigravity/gemini-4-carbon-medium", "zai/glm-5.4"})}
	res, err = PickImplementerWith(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, geminiReady, reversed)
	if err != nil || res.Model != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("a reversed ranking with only antigravity and zai ready = (%+v, %v), want antigravity third", res, err)
	}
	if len(res.Notes) != 2 || !strings.HasPrefix(res.Notes[0], "opencode-go/deepseek-v4.1-flash: ") || !strings.HasPrefix(res.Notes[1], "ollama-cloud/kimi-k2.7-code: ") {
		t.Fatalf("notes = %q", res.Notes)
	}

	res, err = PickImplementerWith(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, nil, geminiOut, PickOptions{Router: rankStub(nil), Demote: map[string]bool{"zai/glm-5.4": true, "antigravity/gemini-4-carbon-medium": true}})
	if err != nil || res.Model != "zai/glm-5.4" || len(res.Notes) != 3 || !strings.HasPrefix(res.Notes[0], "ollama-cloud/") || !strings.HasPrefix(res.Notes[1], "opencode-go/") || !strings.HasPrefix(res.Notes[2], "antigravity/") {
		t.Fatalf("a demoted model must still be used when it is the only ready one: (%+v, %v)", res, err)
	}

	res, err = PickImplementerWith(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, map[string]bool{"zai": true}, geminiOut, PickOptions{Router: rankStub([]string{"zai/glm-5.4"})})
	if err != nil || res.Model != "" || len(res.Notes) != 4 || res.Notes[0] != "router: skipped this session after a quota failure (zai): zai/glm-5.4" || slices.ContainsFunc(res.Notes[1:], func(note string) bool { return strings.HasPrefix(note, "zai/glm-5.4:") }) {
		t.Fatalf("ranked keys outside the candidate list must not be picked: (%+v, %v)", res, err)
	}

	skipped := PickOptions{Stage: "execute", Prompt: "Fix it", Router: rankStub([]string{"zai/glm-5.4"}, "router[stub]: zai/glm-5.4 U=1.00")}
	res, err = PickImplementerWith(ctx, cfg, env.inv, env.models, env.doer, env.endpoints, map[string]bool{"antigravity": true}, geminiReady, skipped)
	if err != nil || res.Model != "zai/glm-5.4" || len(res.Notes) != 3 || res.Notes[0] != "router: skipped this session after a quota failure (antigravity): antigravity/gemini-4-carbon-medium" || res.Notes[1] != "router[stub]: zai/glm-5.4 U=1.00" || res.Notes[2] != `stub saw "execute" "Fix it" [zai/glm-5.4 ollama-cloud/kimi-k2.7-code opencode-go/deepseek-v4.1-flash]` {
		t.Fatalf("a ready top pick leaves only the router notes: (%+v, %v)", res, err)
	}
}

func TestPickImplementerWithMeterProbesEachProviderOnce(t *testing.T) {
	env := newPickerEnv(t)
	ctx := context.Background()
	env.setZai(80)
	var usage atomic.Int32
	meter := availability.NewMeter(env.models, env.doer, env.endpoints, func(ctx context.Context) (availability.Reading, error) {
		usage.Add(1)
		return availability.GeminiReading(ctx, availability.CommandFunc(func(context.Context, string, []string) (availability.CommandOutput, error) {
			return availability.CommandOutput{Stdout: `{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":0.75}]}]}}}`}, nil
		}))
	})
	var seen map[string]float64
	routerFn := func(ctx context.Context, _, _ string, keys []string) Decision {
		seen = make(map[string]float64, len(keys))
		for _, key := range keys {
			if util, ok := meter.Utilization(ctx, key); ok {
				seen[key] = util
			}
		}
		return Decision{Ranked: []Scored{{Key: "zai/glm-5.4"}}}
	}
	res, err := PickImplementerWith(ctx, pickerPrefs(), env.inv, env.models, env.doer, env.endpoints, nil, nil, PickOptions{Stage: "execute", Prompt: "Fix it", Router: routerFn, Meter: meter})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Model != "zai/glm-5.4" || len(res.Notes) != 0 {
		t.Fatalf("the ranked ready model must win without further notes: %+v", res)
	}
	if len(seen) != 2 {
		t.Fatalf("ranking saw utilization for %v, want only the parsed zai and Gemini pools", seen)
	}
	for key, want := range map[string]float64{"zai/glm-5.4": 0.2, "antigravity/gemini-4-carbon-medium": 0.25} {
		if diff := seen[key] - want; diff > 1e-9 || diff < -1e-9 {
			t.Fatalf("ranking saw %s at %v, want %v", key, seen[key], want)
		}
	}
	if want := map[string]int{"/glm": 1, "/mimo": 1, "/go": 1}; !reflect.DeepEqual(env.hitCounts(), want) {
		t.Fatalf("quota endpoint hits = %v, want %v", env.hitCounts(), want)
	}
	if got := usage.Load(); got != 1 {
		t.Fatalf("agy usage calls = %d, want 1", got)
	}

	ranked := PickOptions{Router: rankStub([]string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4"})}
	withoutMeter, err := PickImplementerWith(ctx, pickerPrefs(), env.inv, env.models, env.doer, env.endpoints, nil, nil, ranked)
	if err != nil || withoutMeter.Model != "zai/glm-5.4" || !slices.Equal(withoutMeter.Notes, []string{"antigravity/gemini-4-carbon-medium: Gemini quota check unavailable"}) {
		t.Fatalf("without a meter the nil Gemini check keeps the router's own detail: (%+v, %v)", withoutMeter, err)
	}
	nilGemini, err := PickImplementerWith(ctx, pickerPrefs(), env.inv, env.models, env.doer, env.endpoints, nil, nil, PickOptions{Router: ranked.Router, Meter: availability.NewMeter(env.models, env.doer, env.endpoints, nil)})
	if err != nil || nilGemini.Model != "zai/glm-5.4" || !slices.Equal(nilGemini.Notes, []string{"antigravity/gemini-4-carbon-medium: quota check unavailable"}) {
		t.Fatalf("a meter without a Gemini check reports the availability detail: (%+v, %v)", nilGemini, err)
	}
	if want := map[string]int{"/glm": 3, "/mimo": 1, "/go": 1}; !reflect.DeepEqual(env.hitCounts(), want) {
		t.Fatalf("quota endpoint hits = %v, want %v", env.hitCounts(), want)
	}
}

func TestPickImplementerDemotedCodexBeforeUnscoredGLM(t *testing.T) {
	env := newPickerEnv(t)
	env.setZai(80)
	const kimi, gemini, codex, glm = "opencode-go/kimi-k2.6", "antigravity/gemini-x", "openai-codex/gpt-5.5", "zai/glm-4.7"
	inv := inventory.NewSet([]ports.Model{{Provider: "opencode-go", ID: "kimi-k2.6"}, {Provider: "openai-codex", ID: "gpt-5.5"}, {Provider: "zai", ID: "glm-4.7"}}, nil, []ports.Model{{Provider: "antigravity", ID: "gemini-x"}}, nil)
	fake := portstest.New(t.TempDir(), t.TempDir())
	fake.FindFn = func(provider, id string) (ports.ModelRef, bool) {
		return ports.ModelRef{Provider: provider, ID: id}, true
	}
	fake.APIKeyFn = env.models.APIKey
	cfg := modelconfig.Config{Roles: map[role.Role][]string{role.Implementer: {kimi, gemini, codex, glm}}}
	for _, tc := range []struct {
		name    string
		unknown []string
		want    string
	}{{"snapshot", []string{glm}, codex}, {"degraded", nil, glm}} {
		t.Run(tc.name, func(t *testing.T) {
			opts := PickOptions{Demote: map[string]bool{codex: true}, Router: func(context.Context, string, string, []string) Decision {
				return Decision{Ranked: []Scored{{Key: kimi}, {Key: gemini}}, Unscored: tc.unknown}
			}}
			choice, err := PickImplementerWith(context.Background(), cfg, inv, fake, env.doer, env.endpoints, nil, geminiOut, opts)
			if err != nil || choice.Model != tc.want || len(choice.Notes) != 2 || !strings.HasPrefix(choice.Notes[0], kimi+": ") || !strings.HasPrefix(choice.Notes[1], gemini+": ") {
				t.Fatalf("pick = %+v, %v, want %s", choice, err, tc.want)
			}
		})
	}
}

func TestPickImplementer_Eligibility(t *testing.T) {
	env := newPickerEnv(t)
	ctx := context.Background()
	piModels := []ports.Model{
		{Provider: "opencode-go", ID: "grok-4.7"},
		{Provider: "opencode-go", ID: "kimi-k3.1-pro"},
		{Provider: "zai", ID: "glm-5.4"},
	}
	inv := inventory.NewSet(piModels, nil, nil, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"usage": map[string]any{
				"rolling": map[string]any{"status": "ok", "percent": 0},
				"weekly":  map[string]any{"status": "ok", "percent": 0},
				"monthly": map[string]any{"status": "ok", "percent": 0},
			},
		})
	}))
	t.Cleanup(srv.Close)
	endpoints := availability.Endpoints{Go: srv.URL + "/go", GLM: env.endpoints.GLM, Mimo: env.endpoints.Mimo}
	fake := portstest.New(t.TempDir(), t.TempDir())
	fake.FindFn = func(provider, id string) (ports.ModelRef, bool) {
		return ports.ModelRef{Provider: provider, ID: id}, true
	}
	fake.APIKeyFn = func(context.Context, string) (string, error) { return "key", nil }
	fake.AvailableFn = func(context.Context) ([]ports.Model, error) { return slices.Clone(piModels), nil }

	cfg := modelconfig.Config{Roles: map[role.Role][]string{
		role.Implementer: {"opencode-go/grok-4.7", "opencode-go/kimi-k3.1-pro"},
	}}
	res, err := pickImplementer(ctx, cfg, inv, fake, srv.Client(), endpoints, nil, nil)
	if err != nil {
		t.Fatalf("PickImplementer err = %v", err)
	}
	if res.Model != "opencode-go/kimi-k3.1-pro" {
		t.Fatalf("Model = %q, want opencode-go/kimi-k3.1-pro", res.Model)
	}
	if !slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, "opencode-go/grok-4.7") }) {
		t.Fatalf("notes = %q, want grok-4.7 named as ineligible", res.Notes)
	}

	allBad := modelconfig.Config{Roles: map[role.Role][]string{
		role.Implementer: {"opencode-go/grok-4.7"},
	}}
	none, err := pickImplementer(ctx, allBad, inv, fake, srv.Client(), endpoints, nil, nil)
	if err != nil {
		t.Fatalf("pickImplementer(all ineligible) err = %v", err)
	}
	if none.Model != "" || !slices.Contains(none.Notes, DetailNoEligibleImplementer) {
		t.Fatalf("all ineligible = %+v, want empty model and %q", none, DetailNoEligibleImplementer)
	}

	var decision Decision
	routerFn := func(_ context.Context, _, _ string, keys []string) Decision {
		decision = Decision{
			Source: "stub",
			Notes:  []string{"router[stub]: opencode-go/kimi-k3.1-pro U=0.90 [standard]"},
			Ranked: []Scored{{Key: "opencode-go/kimi-k3.1-pro", U: 0.9}},
		}
		return decision
	}
	choice, err := PickImplementerWith(ctx, cfg, inv, fake, srv.Client(), endpoints, nil, nil, PickOptions{Stage: "execute", Prompt: "Fix it", Router: routerFn})
	if err != nil {
		t.Fatalf("PickImplementerWith err = %v", err)
	}
	if choice.Model != "opencode-go/kimi-k3.1-pro" {
		t.Fatalf("Model = %q, want opencode-go/kimi-k3.1-pro", choice.Model)
	}
	if len(choice.Notes) < len(decision.Notes) || !slices.Equal(choice.Notes[:len(decision.Notes)], decision.Notes) {
		t.Fatalf("decision.Notes must be prefix of choice.Notes: got %q, prefix %q", choice.Notes, decision.Notes)
	}
	if !slices.ContainsFunc(choice.Notes[len(decision.Notes):], func(n string) bool { return strings.Contains(n, "opencode-go/grok-4.7") }) {
		t.Fatalf("eligibility note must follow decision.Notes: %q", choice.Notes)
	}
}
