package worker_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/availability"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/router"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker/workertest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

var livebenchCategories = []string{"reasoning", "coding", "long_agentic", "browser", "data_analysis", "research", "design"}

func uniform(v float64) map[string]float64 {
	out := make(map[string]float64, len(livebenchCategories))
	for _, category := range livebenchCategories {
		out[category] = v
	}
	return out
}

func scoreRow(coding, reasoning float64) map[string]float64 {
	out := uniform(50)
	out["coding"], out["long_agentic"], out["browser"], out["reasoning"] = coding, coding, coding, reasoning
	return out
}

func snapshotFavouring(models map[string]map[string]float64) router.Snapshot {
	return router.Snapshot{
		Release: "2025-06-01",
		Fetched: time.Now(),
		P10:     uniform(50),
		P90:     uniform(90),
		Models:  models,
	}
}

func (e *env) enableRouter(t *testing.T, snap router.Snapshot, mutate func(*modelconfig.Router)) {
	t.Helper()
	e.enableRouterConfig(t, snap, testPrefs(), mutate)
}

func (e *env) enableRouterConfig(t *testing.T, snap router.Snapshot, cfg modelconfig.Config, mutate func(*modelconfig.Router)) {
	t.Helper()
	must(t, router.WriteSnapshot(router.SnapshotPath(e.agentDir), snap))
	block := &modelconfig.Router{Enabled: true, Decider: "zai/glm-5.3-flash"}
	if mutate != nil {
		mutate(block)
	}
	cfg.Router = block
	deps := e.deps(cfg, router.NewEscalator(), router.NewClassifier())
	e.agy = worker.NewAgyWorker(deps)
	e.impl = worker.NewImplementWorker(deps)
}

func (e *env) scriptDecider(reply string) *int {
	calls := 0
	e.fake.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		calls++
		if req.Model != (ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"}) {
			return ports.CompleteResponse{}, fmt.Errorf("unexpected decider %s", req.Model.Key())
		}
		return ports.CompleteResponse{StopReason: "stop", Content: []ports.ContentBlock{{Type: "text", Text: reply}}}, nil
	}
	return &calls
}

func (e *env) routerNotes(res worker.ToolResult) []string {
	notes, _ := res.Details["router"].([]string)
	return notes
}

func hasPrefix(notes []string, prefix string) bool {
	return slices.ContainsFunc(notes, func(note string) bool { return strings.HasPrefix(note, prefix) })
}

func TestRouter_ImplementWorkerPicksTheFavouredModel(t *testing.T) {
	e := newEnv(t)
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"gemini-4-carbon-medium": scoreRow(80, 80),
		"glm-5.4":                scoreRow(60, 60),
		"kimi-k2.7-code":         scoreRow(95, 70),
		"deepseek-v4.1-flash":    scoreRow(70, 70),
	}), nil)
	calls := e.scriptDecider(`{"c":"coding","p":0.9}`)
	store := workflow.New(e.agentDir)
	run := store.RunDir("run-route1")
	write(t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	write(t, filepath.Join(run, "task.md"), "Fix retry\n")
	write(t, filepath.Join(run, "03_plan", "output", "plan.md"), "1. edit retry.go\n")
	e.set(func() {
		e.geminiRemaining = 0.8
		e.piResponse = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done."}]}}`
	})
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	ctx := context.Background()
	params := worker.ImplementParams{Prompt: "Only step 1", RunID: "run-route1"}

	done, err := e.impl.Execute(ctx, params, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "ollama-cloud/kimi-k2.7-code" || done.Details["edits"] != 0 {
		t.Fatalf("routed result = %+v", done)
	}
	notes := e.routerNotes(done)
	if len(notes) != 2 || notes[0] != "router[prior]: ollama-cloud/kimi-k2.7-code U=0.94 [standard] | opencode-go/deepseek-v4.1-flash U=0.60 [light]" || notes[1] != "router: tier ceiling standard for execute; above-ceiling models kept as fallbacks" {
		t.Fatalf("router notes = %q", notes)
	}
	if !strings.HasSuffix(done.Text, "\n\nRouter: "+strings.Join(notes, "; ")) {
		t.Fatalf("the primary must see the router note: %q", done.Text)
	}
	if *calls != 0 {
		t.Fatalf("the execute prior must skip the decider: %d calls", *calls)
	}
	if usage := agyUsageCalls(e); usage != 1 {
		t.Fatalf("ranking must read Gemini quota exactly once per dispatch: %d agy usage calls among %v", usage, e.runner.Names())
	}
	if model, ok := agyReviewModel(e); ok {
		t.Fatalf("the top-ranked ready model must be used, so Antigravity is never run: %q", model)
	}
	if len(e.fake.SetModels) != 0 {
		t.Fatal("the router must never switch the primary model")
	}
	if pi, ok := firstCall(e, "pi"); !ok || !slices.Contains(pi.Args, "ollama-cloud/kimi-k2.7-code") {
		t.Fatalf("pi argv = %q", pi.Args)
	}
	updates := widgetLineCalls(e)
	if !slices.ContainsFunc(updates, func(lines []string) bool { return hasPrefix(lines, "   router[prior]: ") }) {
		t.Fatalf("the router note must reach the widget/onUpdate feed: %q", updates)
	}
	logPath, _, _ := strings.Cut(strings.SplitN(done.Text, "; activity log: ", 2)[1], "\n")
	content, err := os.ReadFile(logPath)
	must(t, err)
	if !strings.Contains(string(content), notes[0]+"\n") {
		t.Fatalf("activity log must record the router note: %q", content)
	}

	e.runner.Reset()
	retry, err := e.impl.Execute(ctx, params, nil)
	must(t, err)
	if retry.IsError || retry.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("the second identical dispatch must demote the model already used: %+v", retry)
	}
	notes = e.routerNotes(retry)
	want := "router: retry 1; floor raised to 0.65; tier ceiling frontier; demoted ollama-cloud/kimi-k2.7-code"
	if !hasPrefix(notes, "router[prior]: ollama-cloud/kimi-k2.7-code U=0.94 [standard] | antigravity/gemini-4-carbon-medium U=0.75 [frontier]") || !slices.Contains(notes, want) {
		t.Fatalf("retry notes = %q, want %q", notes, want)
	}
	if !strings.HasSuffix(retry.Text, "\n\nRouter: "+strings.Join(notes, "; ")) {
		t.Fatalf("retry text = %q", retry.Text)
	}

	e.runner.Reset()
	third, err := e.impl.Execute(ctx, params, nil)
	must(t, err)
	if third.IsError || third.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("the third dispatch must demote both used models behind the rest of the configured order: %+v", third)
	}
	notes = e.routerNotes(third)
	if !slices.Contains(notes, "router: retry 2; floor raised to 0.80; tier ceiling frontier; demoted antigravity/gemini-4-carbon-medium, ollama-cloud/kimi-k2.7-code") {
		t.Fatalf("third notes = %q", notes)
	}

	e.runner.Reset()
	e.set(func() {
		e.geminiRemaining = 0
		e.goLimited = true
		e.zaiUsed = 100
	})
	onlyReady, err := e.impl.Execute(ctx, params, nil)
	must(t, err)
	if onlyReady.IsError || onlyReady.Details["model"] != "ollama-cloud/kimi-k2.7-code" {
		t.Fatalf("a demoted model must still be used when it is the only ready one: %+v", onlyReady)
	}
	notes = e.routerNotes(onlyReady)
	probeOrder := []string{"router[prior]: ollama-cloud/kimi-k2.7-code U=1.00 [standard]", "router: retry 3; floor raised to 0.90; tier ceiling frontier; demoted antigravity/gemini-4-carbon-medium, ollama-cloud/kimi-k2.7-code, zai/glm-5.4", "opencode-go/deepseek-v4.1-flash: 0% included headroom", "antigravity/gemini-4-carbon-medium: 0% Gemini quota remaining", "zai/glm-5.4: 0% included headroom"}
	if !slices.Equal(notes, probeOrder) {
		t.Fatalf("not-ready fallbacks must be noted in probe order: %q", notes)
	}

	e.runner.Reset()
	e.set(func() {
		e.ollamaRemaining = 0
		e.zaiUsed = 100
	})
	blocked, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1, nothing is ready", RunID: "run-route1"}, nil)
	must(t, err)
	if !blocked.IsError || blocked.Details["model"] != nil {
		t.Fatalf("blocked = %+v", blocked)
	}
	if notes := e.routerNotes(blocked); !hasPrefix(notes, "router[prior]: ") {
		t.Fatalf("blocked router notes = %q", notes)
	}
	if !strings.HasPrefix(blocked.Text, "No implementation model has quota right now (router[prior]: ") {
		t.Fatalf("blocked text = %q", blocked.Text)
	}

	e.runner.Reset()
	other, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 2", RunID: "run-route1"}, nil)
	must(t, err)
	notes = e.routerNotes(other)
	if slices.Contains(notes, "router: retry") {
		t.Fatalf("a new task text or run must start without demotions: %q", notes)
	}
	if len(e.fake.SetModels) != 0 || *calls != 0 {
		t.Fatalf("setModel calls = %d, decider calls = %d", len(e.fake.SetModels), *calls)
	}
}

func TestRouter_ImplementerFavouredNotReadyFallsThrough(t *testing.T) {
	e := newEnv(t)
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"gemini-4-carbon-medium": scoreRow(60, 60),
		"glm-5.4":                scoreRow(70, 70),
		"kimi-k2.7-code":         scoreRow(95, 70),
	}), func(block *modelconfig.Router) {
		step := 0.1
		block.RetryFloorStep = &step
		block.WorkerCandidates = []string{"ollama-cloud/kimi-k2.7-code", "zai/glm-5.4"}
	})
	run := workflow.New(e.agentDir).RunDir("run-route3")
	write(t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	write(t, filepath.Join(run, "task.md"), "Fix retry\n")
	e.set(func() {
		e.geminiRemaining = 0.8
		e.ollamaRemaining = 0
		e.piResponse = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done."}]}}`
	})
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	res, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "Step 1", RunID: "run-route3"}, nil)
	must(t, err)
	if res.IsError || res.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("result = %+v, want the next ranked ready model", res)
	}
	notes := e.routerNotes(res)
	if !hasPrefix(notes, "router[prior]: ollama-cloud/kimi-k2.7-code U=") || !slices.Contains(notes, "ollama-cloud/kimi-k2.7-code: 0% included headroom") {
		t.Fatalf("notes = %q, want the ranking then the not-ready favourite", notes)
	}
	if hasPrefix(notes, "router[prior]: antigravity") || len(notes) != 3 || notes[2] != "ollama-cloud/kimi-k2.7-code: 0% included headroom" {
		t.Fatalf("keys outside workerCandidates must be demoted, not ranked: %q", notes)
	}
	if len(e.fake.SetModels) != 0 {
		t.Fatal("the router must never switch the primary model")
	}
}

func TestRouter_AgyDiscoveryFavoursTheRankedScout(t *testing.T) {
	e := newEnv(t)
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"glm-5.3-flash":   scoreRow(60, 60),
		"mimo-v2.6-flash": scoreRow(50, 95),
	}), nil)
	calls := e.scriptDecider(`{"c":"reasoning","p":0.9,"alt":"language"}`)
	ctx := context.Background()

	explored, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the routed architecture"}, nil)
	must(t, err)
	if explored.IsError || explored.Details["model"] != "opencode-go/mimo-v2.6-flash" {
		t.Fatalf("explored = %+v, want the idle quota pool behind the same scout model", explored)
	}
	notes := e.routerNotes(explored)
	if len(notes) != 2 || !strings.HasPrefix(notes[0], "router[classifier]: opencode-go/mimo-v2.6-flash U=0.80 [light] | ollama-cloud/mimo-v2.6-flash U=0.49 [light]") || notes[1] != "router: Pareto-dominated: ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("router notes = %q", notes)
	}
	if !strings.HasSuffix(explored.Text, "\n\nRouter: "+strings.Join(notes, "; ")) {
		t.Fatalf("explored text = %q", explored.Text)
	}
	if *calls != 1 || len(e.promptLabels()) != 0 {
		t.Fatalf("one decider call and no picker expected: %d %q", *calls, e.promptLabels())
	}
	pi, _ := e.runner.Last()
	if !slices.Contains(pi.Args, "opencode-go/mimo-v2.6-flash") {
		t.Fatalf("pi argv = %q", pi.Args)
	}

	e.runner.Reset()
	again, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the routed architecture"}, nil)
	must(t, err)
	if again.IsError || again.Details["model"] != "ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("the second identical dispatch must demote the scout already used: %+v", again)
	}
	notes = e.routerNotes(again)
	want := []string{"router[cache]: opencode-go/mimo-v2.6-flash U=0.80 [light] | ollama-cloud/mimo-v2.6-flash U=0.49 [light]", "router: Pareto-dominated: ollama-cloud/mimo-v2.6-flash", "router: retry 1; floor raised to 0.50; tier ceiling frontier; demoted opencode-go/mimo-v2.6-flash"}
	if !slices.Equal(notes, want) {
		t.Fatalf("second notes = %q, want %q", notes, want)
	}
	if *calls != 1 {
		t.Fatalf("the classifier cache must make the second dispatch free: %d calls", *calls)
	}

	e.runner.Reset()
	e.resetPrompts()
	e.set(func() { e.goLimited = true })
	forced, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the routed architecture", Model: "ollama-cloud/mimo-v2.6-flash"}, nil)
	must(t, err)
	if forced.IsError || forced.Details["model"] != "ollama-cloud/mimo-v2.6-flash" || forced.Details["router"] != nil {
		t.Fatalf("an explicit model bypasses the router: %+v", forced)
	}
	if *calls != 1 {
		t.Fatalf("an explicit model must not call the decider: %d", *calls)
	}

	e.runner.Reset()
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"glm-5.3-flash":   scoreRow(60, 60),
		"mimo-v2.6-flash": scoreRow(50, 95),
	}), func(block *modelconfig.Router) {
		block.WorkerCandidates = []string{"zai/glm-5.3-flash"}
	})
	calls = e.scriptDecider(`{"c":"reasoning","p":0.9}`)
	limited, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the routed architecture"}, nil)
	must(t, err)
	if limited.IsError || limited.Details["model"] != "zai/glm-5.3-flash" {
		t.Fatalf("workerCandidates must restrict the ranking: %+v", limited)
	}
	if *calls != 1 {
		t.Fatalf("a restricted dispatch classifies once: %d calls", *calls)
	}
	if notes := e.routerNotes(limited); len(notes) != 1 || !strings.HasPrefix(notes[0], "router[classifier]: zai/glm-5.3-flash U=") {
		t.Fatalf("notes = %q", notes)
	}

	e.set(func() {
		e.zaiUsed = 100
		e.ollamaRemaining = 0
	})
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"glm-5.3-flash":   scoreRow(60, 60),
		"mimo-v2.6-flash": scoreRow(50, 95),
	}), nil)
	_, err = e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the exhausted architecture"}, nil)
	if err == nil || err.Error() != "No research model selected. No model request was sent." {
		t.Fatalf("err = %v, want the regular no-model error", err)
	}
	if len(e.fake.SetModels) != 0 {
		t.Fatal("the router must never switch the primary model")
	}
}

func agyReviewModel(e *env) (string, bool) {
	for _, call := range e.runner.Calls() {
		if call.Name == "agy" && len(call.Args) > 1 && call.Args[0] == "--model" {
			return call.Args[1], true
		}
	}
	return "", false
}

func countCalls(calls []workertest.Call, name, first string) int {
	n := 0
	for _, call := range calls {
		if call.Name == name && len(call.Args) > 0 && call.Args[0] == first {
			n++
		}
	}
	return n
}

func agyUsageCalls(e *env) int {
	return countCalls(e.runner.Calls(), "agy", "usage")
}

func firstCall(e *env, name string) (workertest.Call, bool) {
	for _, call := range e.runner.Calls() {
		if call.Name == name {
			return call, true
		}
	}
	return workertest.Call{}, false
}

func TestRouter_AgyReviewFollowsTheRankedModel(t *testing.T) {
	e := newEnv(t)
	e.stagedRun(true)
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"gemini-4-hydrogen-low":  scoreRow(60, 60),
		"gemini-4-carbon-medium": scoreRow(60, 60),
		"glm-5.4":                scoreRow(95, 95),
	}), nil)
	calls := e.scriptDecider(`{"c":"coding","p":0.9}`)
	e.set(func() { e.geminiRemaining = 0.8 })
	ctx := context.Background()
	params := worker.AgyParams{Prompt: "Review the retry change", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}

	review, err := e.agy.Execute(ctx, params, nil)
	must(t, err)
	if review.IsError || review.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("review = %+v, want the Pi reviewer", review)
	}
	notes := e.routerNotes(review)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "router[classifier]: zai/glm-5.4 U=") {
		t.Fatalf("router notes = %q", notes)
	}
	if !strings.HasSuffix(review.Text, "\n\nRouter: "+strings.Join(notes, "; ")) {
		t.Fatalf("staged text = %q", review.Text)
	}
	if names := e.runner.Names(); !slices.Contains(names, "pi") || agyUsageCalls(e) != 1 {
		t.Fatalf("the Pi reviewer runs through pi, and ranking reads Gemini quota once: %v", names)
	}
	if model, ok := agyReviewModel(e); ok {
		t.Fatalf("the Pi reviewer must not run Antigravity: %q", model)
	}
	if pi, _ := e.runner.Last(); pi.Name != "pi" || !slices.Contains(pi.Args, "zai/glm-5.4") {
		t.Fatalf("pi argv = %q", pi.Args)
	}
	if *calls != 1 {
		t.Fatalf("decider calls = %d", *calls)
	}

	e.runner.Reset()
	again, err := e.agy.Execute(ctx, params, nil)
	must(t, err)
	if again.IsError || again.Details["model"] != "gemini-4-hydrogen-low" {
		t.Fatalf("second review = %+v, want the next ranked ready model", again)
	}
	notes = e.routerNotes(again)
	want := []string{"router[cache]: zai/glm-5.4 U=", "router: retry 1; floor raised to 0.50; tier ceiling frontier; demoted zai/glm-5.4"}
	if len(notes) != 2 || !strings.HasPrefix(notes[0], want[0]) || notes[1] != want[1] {
		t.Fatalf("second notes = %q, want %q", notes, want)
	}
	if model, ok := agyReviewModel(e); !ok || model != "gemini-4-hydrogen-low" {
		t.Fatalf("agy --model = %q, %v", model, ok)
	}
	if *calls != 1 {
		t.Fatalf("the classifier cache must make the second dispatch free: %d calls", *calls)
	}

	e.runner.Reset()
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"gemini-4-hydrogen-low":  scoreRow(60, 60),
		"gemini-4-carbon-medium": scoreRow(95, 95),
		"glm-5.4":                scoreRow(60, 60),
	}), nil)
	calls = e.scriptDecider(`{"c":"coding","p":0.9}`)
	second, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Review the carbon change", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}, nil)
	must(t, err)
	if second.IsError || second.Details["model"] != "gemini-4-carbon-medium" {
		t.Fatalf("review = %+v, want the ranked Antigravity model", second)
	}
	if notes := e.routerNotes(second); len(notes) != 1 || !strings.HasPrefix(notes[0], "router[classifier]: antigravity/gemini-4-carbon-medium U=") {
		t.Fatalf("notes = %q", notes)
	}
	if model, ok := agyReviewModel(e); !ok || model != "gemini-4-carbon-medium" {
		t.Fatalf("agy --model = %q, %v", model, ok)
	}
	if slices.Contains(e.runner.Names(), "pi") {
		t.Fatalf("an Antigravity review runs through agy: %v", e.runner.Names())
	}
	if *calls != 1 {
		t.Fatalf("decider calls = %d", *calls)
	}

	e.runner.Reset()
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"gemini-4-hydrogen-low":  scoreRow(60, 60),
		"gemini-4-carbon-medium": scoreRow(80, 80),
		"glm-5.4":                scoreRow(95, 95),
	}), nil)
	calls = e.scriptDecider(`{"c":"coding","p":0.9}`)
	e.set(func() { e.zaiUsed = 100 })
	fallback, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Review the exhausted change", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}, nil)
	must(t, err)
	if fallback.IsError || fallback.Details["model"] != "gemini-4-carbon-medium" {
		t.Fatalf("review = %+v, want the next ranked ready model", fallback)
	}
	notes = e.routerNotes(fallback)
	want = []string{"router[classifier]: zai/glm-5.4 U=0.95 [standard] | antigravity/gemini-4-carbon-medium U=0.71 [frontier]", "router: Pareto-dominated: antigravity/gemini-4-carbon-medium", "zai/glm-5.4: 0% included headroom"}
	if !slices.Equal(notes, want) {
		t.Fatalf("notes = %q, want %q", notes, want)
	}
	if model, ok := agyReviewModel(e); !ok || model != "gemini-4-carbon-medium" {
		t.Fatalf("agy --model = %q, %v", model, ok)
	}
	if *calls != 1 {
		t.Fatalf("decider calls = %d", *calls)
	}
	if len(e.fake.SetModels) != 0 {
		t.Fatal("the router must never switch the primary model")
	}
}

func TestRouter_AgyReviewRanksWithOnlyADecider(t *testing.T) {
	e := newEnv(t)
	e.stagedRun(true)
	snap := snapshotFavouring(map[string]map[string]float64{
		"gemini-4-hydrogen-low":  scoreRow(60, 60),
		"gemini-4-carbon-medium": scoreRow(60, 60),
		"glm-5.4":                scoreRow(95, 95),
	})
	e.enableRouter(t, snap, func(block *modelconfig.Router) { block.Enabled = false })
	calls := e.scriptDecider(`{"c":"coding","p":0.9}`)
	e.set(func() { e.geminiRemaining = 0.8 })
	ctx := context.Background()

	review, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Review with a decider only", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}, nil)
	must(t, err)
	if review.IsError || review.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("review = %+v, want the ranked reviewer", review)
	}
	if notes := e.routerNotes(review); len(notes) != 1 || !strings.HasPrefix(notes[0], "router[classifier]: zai/glm-5.4 U=") {
		t.Fatalf("router notes = %q", notes)
	}
	if *calls != 1 {
		t.Fatalf("decider calls = %d", *calls)
	}

	explored, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the architecture with a decider only"}, nil)
	must(t, err)
	if explored.IsError || explored.Details["model"] != "zai/glm-5.3-flash" || explored.Details["router"] != nil || strings.Contains(explored.Text, "Router:") {
		t.Fatalf("discovery = %+v, want the preference order without ranking", explored)
	}
	if *calls != 1 {
		t.Fatalf("a disabled router must not rank discovery: %d calls", *calls)
	}

	e.runner.Reset()
	e.fake.FindFn = func(provider, id string) (ports.ModelRef, bool) {
		if id == "glm-5.3-flash" {
			return ports.ModelRef{}, false
		}
		return ports.ModelRef{Provider: provider, ID: id}, true
	}
	prior, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Review with an unlisted decider", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}, nil)
	must(t, err)
	if prior.IsError || prior.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("review = %+v, want the reviewer on the priors", prior)
	}
	if notes := e.routerNotes(prior); len(notes) != 1 || !strings.HasPrefix(notes[0], "router[fallback]: zai/glm-5.4 U=") {
		t.Fatalf("router notes = %q, want the fallback source", notes)
	}
	if *calls != 1 {
		t.Fatalf("an unlisted decider must not be called: %d calls", *calls)
	}
}

func TestRouter_AgyReviewUnrankedWithoutADecider(t *testing.T) {
	e := newEnv(t)
	e.stagedRun(true)
	snap := snapshotFavouring(map[string]map[string]float64{
		"gemini-4-hydrogen-low":  scoreRow(60, 60),
		"gemini-4-carbon-medium": scoreRow(60, 60),
		"glm-5.4":                scoreRow(95, 95),
	})
	e.enableRouter(t, snap, func(block *modelconfig.Router) {
		block.Enabled = false
		block.Decider = ""
	})
	calls := e.scriptDecider(`{"c":"coding","p":0.9}`)
	e.set(func() { e.geminiRemaining = 0.8 })
	ctx := context.Background()
	params := worker.AgyParams{Prompt: "Review without a decider", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}

	preference, err := e.agy.Execute(ctx, params, nil)
	must(t, err)
	if preference.IsError || preference.Details["model"] != "gemini-4-hydrogen-low" || preference.Details["router"] != nil || strings.Contains(preference.Text, "Router:") {
		t.Fatalf("review = %+v, want the first Antigravity preference", preference)
	}
	if model, ok := agyReviewModel(e); !ok || model != "gemini-4-hydrogen-low" {
		t.Fatalf("agy --model = %q, %v", model, ok)
	}
	if *calls != 0 {
		t.Fatalf("without a decider nothing is ranked: %d calls", *calls)
	}

	e.runner.Reset()
	bare := e.deps(func() modelconfig.Config {
		cfg := testPrefs()
		cfg.Router = &modelconfig.Router{Enabled: true, Decider: "zai/glm-5.3-flash"}
		return cfg
	}(), nil, nil)
	plain, err := worker.NewAgyWorker(bare).Execute(ctx, worker.AgyParams{Prompt: "Review without an escalator", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}, nil)
	if err != nil || plain.Details["model"] != "gemini-4-hydrogen-low" || plain.Details["router"] != nil || *calls != 0 {
		t.Fatalf("without an escalator nothing is ranked: (%+v, %v) calls %d", plain, err, *calls)
	}
}

func TestRouter_DisabledLeavesTheAgyWorkerAlone(t *testing.T) {
	e := newEnv(t)
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"glm-5.3-flash":   scoreRow(60, 60),
		"mimo-v2.6-flash": scoreRow(50, 95),
	}), func(block *modelconfig.Router) { block.Enabled = false })
	calls := e.scriptDecider(`{"c":"reasoning","p":0.9}`)
	explored, err := e.agy.Execute(context.Background(), worker.AgyParams{Prompt: "Map the plain architecture"}, nil)
	must(t, err)
	if explored.IsError || explored.Details["model"] != "zai/glm-5.3-flash" || explored.Details["router"] != nil || strings.Contains(explored.Text, "Router:") {
		t.Fatalf("disabled router = %+v", explored)
	}
	if *calls != 0 || len(e.fake.SetModels) != 0 {
		t.Fatalf("disabled router must not call the decider: %d", *calls)
	}

	e.set(func() {
		e.zaiUsed = 0
		e.ollamaRemaining = 8
		e.goLimited = false
	})
	bare := e.deps(func() modelconfig.Config {
		cfg := testPrefs()
		cfg.Router = &modelconfig.Router{Enabled: true, Decider: "zai/glm-5.3-flash"}
		return cfg
	}(), nil, nil)
	plain, err := worker.NewAgyWorker(bare).Execute(context.Background(), worker.AgyParams{Prompt: "Map the bare architecture"}, nil)
	if err != nil || plain.Details["model"] != "zai/glm-5.3-flash" || plain.Details["router"] != nil || *calls != 0 {
		t.Fatalf("without an escalator the router stays off: (%+v, %v) calls %d", plain, err, *calls)
	}
}

func expectHits(t *testing.T, e *env, want map[string]int, usage int) {
	t.Helper()
	if hits := e.hits(); !maps.Equal(hits, want) {
		t.Fatalf("each meter must be read once per dispatch: endpoint hits %v, want %v", hits, want)
	}
	if got := agyUsageCalls(e); got != usage {
		t.Fatalf("agy usage calls = %d, want %d", got, usage)
	}
}

func TestRouter_QuotaUtilizationRanksTheImplementerPools(t *testing.T) {
	e := newEnv(t)
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"gemini-4-carbon-medium": uniform(60),
		"glm-5.4":                uniform(60),
		"kimi-k2.7-code":         uniform(70),
		"deepseek-v4.1-flash":    uniform(70),
	}), nil)
	run := workflow.New(e.agentDir).RunDir("run-quota1")
	write(t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	write(t, filepath.Join(run, "task.md"), "Fix retry\n")
	e.set(func() {
		e.geminiRemaining = 0.5
		e.ollamaRemaining = 100
		e.goUsed = 95
		e.piResponse = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done."}]}}`
	})
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	ctx := context.Background()

	idle, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-quota1"}, nil)
	must(t, err)
	notes := e.routerNotes(idle)
	want := []string{"router[prior]: ollama-cloud/kimi-k2.7-code U=0.63 [standard] | opencode-go/deepseek-v4.1-flash U=0.47 [light]", "router: Pareto-dominated: opencode-go/deepseek-v4.1-flash"}
	if idle.IsError || idle.Details["model"] != "ollama-cloud/kimi-k2.7-code" || !slices.Equal(notes, want) {
		t.Fatalf("the idle pool must outrank the near-exhausted one for the same quality: %+v notes %q", idle, notes)
	}
	expectHits(t, e, map[string]int{"/mimo": 1, "/go": 1}, 1)

	e.runner.Reset()
	e.set(func() {
		e.ollamaRemaining = 5
		e.goUsed = 0
	})
	busy, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 2", RunID: "run-quota1"}, nil)
	must(t, err)
	notes = e.routerNotes(busy)
	want = []string{"router[prior]: opencode-go/deepseek-v4.1-flash U=0.63 [light] | ollama-cloud/kimi-k2.7-code U=0.47 [standard]", "router: Pareto-dominated: ollama-cloud/kimi-k2.7-code"}
	if busy.IsError || busy.Details["model"] != "opencode-go/deepseek-v4.1-flash" || !slices.Equal(notes, want) {
		t.Fatalf("the pools must swap once the other one is nearly spent: %+v notes %q", busy, notes)
	}
	expectHits(t, e, map[string]int{"/mimo": 2, "/go": 2}, 1)
}

func TestRouter_QuotaUtilizationRanksTheScoutPools(t *testing.T) {
	e := newEnv(t)
	e.enableRouter(t, snapshotFavouring(map[string]map[string]float64{
		"glm-5.3-flash":   uniform(60),
		"mimo-v2.6-flash": uniform(90),
	}), nil)
	calls := e.scriptDecider(`{"c":"reasoning","p":0.9}`)
	ctx := context.Background()
	e.set(func() {
		e.ollamaRemaining = 100
		e.goUsed = 95
	})

	idle, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the quota-aware architecture"}, nil)
	must(t, err)
	notes := e.routerNotes(idle)
	want := []string{"router[classifier]: ollama-cloud/mimo-v2.6-flash U=1.26 [light] | opencode-go/mimo-v2.6-flash U=0.94 [light]", "router: Pareto-dominated: opencode-go/mimo-v2.6-flash"}
	if idle.IsError || idle.Details["model"] != "ollama-cloud/mimo-v2.6-flash" || !slices.Equal(notes, want) {
		t.Fatalf("the idle pool must outrank the near-exhausted one for the same scout: %+v notes %q", idle, notes)
	}
	expectHits(t, e, map[string]int{"/mimo": 1, "/go": 1}, 0)

	e.runner.Reset()
	e.set(func() {
		e.ollamaRemaining = 5
		e.goUsed = 0
	})
	busy, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the spent quota architecture"}, nil)
	must(t, err)
	notes = e.routerNotes(busy)
	want = []string{"router[classifier]: opencode-go/mimo-v2.6-flash U=1.26 [light] | ollama-cloud/mimo-v2.6-flash U=0.94 [light]", "router: Pareto-dominated: ollama-cloud/mimo-v2.6-flash"}
	if busy.IsError || busy.Details["model"] != "opencode-go/mimo-v2.6-flash" || !slices.Equal(notes, want) {
		t.Fatalf("the pools must swap once the other one is nearly spent: %+v notes %q", busy, notes)
	}
	expectHits(t, e, map[string]int{"/mimo": 2, "/go": 2}, 0)
	if *calls != 2 {
		t.Fatalf("each new prompt is classified once: %d calls", *calls)
	}
}

func TestRouter_QuotaUtilizationRanksTheReviewerPools(t *testing.T) {
	e := newEnv(t)
	e.stagedRun(true)
	cfg := testPrefs()
	cfg.Antigravity = []string{"gemini-4-carbon-medium"}
	cfg.Reviewer = []string{"ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash"}
	e.enableRouterConfig(t, snapshotFavouring(map[string]map[string]float64{
		"gemini-4-carbon-medium": uniform(60),
		"kimi-k2.7-code":         uniform(70),
		"deepseek-v4.1-flash":    uniform(70),
	}), cfg, nil)
	calls := e.scriptDecider(`{"c":"coding","p":0.9}`)
	ctx := context.Background()
	e.set(func() {
		e.geminiRemaining = 0.5
		e.ollamaRemaining = 100
		e.goUsed = 95
	})

	idle, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Review the quota-aware change", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}, nil)
	must(t, err)
	notes := e.routerNotes(idle)
	want := []string{"router[classifier]: ollama-cloud/kimi-k2.7-code U=0.63 [standard] | opencode-go/deepseek-v4.1-flash U=0.47 [light]", "router: Pareto-dominated: opencode-go/deepseek-v4.1-flash"}
	if idle.IsError || idle.Details["model"] != "ollama-cloud/kimi-k2.7-code" || !slices.Equal(notes, want) {
		t.Fatalf("the idle pool must outrank the near-exhausted one for the same reviewer: %+v notes %q", idle, notes)
	}
	if pi, _ := e.runner.Last(); pi.Name != "pi" || !slices.Contains(pi.Args, "ollama-cloud/kimi-k2.7-code") {
		t.Fatalf("the ranked Pi reviewer runs through pi: %q", pi.Args)
	}
	expectHits(t, e, map[string]int{"/mimo": 1, "/go": 1}, 1)

	e.runner.Reset()
	e.set(func() {
		e.ollamaRemaining = 5
		e.goUsed = 0
	})
	busy, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Review the spent quota change", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}, nil)
	must(t, err)
	notes = e.routerNotes(busy)
	want = []string{"router[classifier]: opencode-go/deepseek-v4.1-flash U=0.63 [light] | ollama-cloud/kimi-k2.7-code U=0.47 [standard]", "router: Pareto-dominated: ollama-cloud/kimi-k2.7-code"}
	if busy.IsError || busy.Details["model"] != "opencode-go/deepseek-v4.1-flash" || !slices.Equal(notes, want) {
		t.Fatalf("the pools must swap once the other one is nearly spent: %+v notes %q", busy, notes)
	}
	expectHits(t, e, map[string]int{"/mimo": 2, "/go": 2}, 1)
	if *calls != 2 {
		t.Fatalf("each new prompt is classified once: %d calls", *calls)
	}
}

func TestRouter_DroppedScoutNeverDispatched(t *testing.T) {
	const scored, unscored = "zai/glm-5.3-flash", "ollama-cloud/mimo-v2.6-flash"
	for _, tc := range []struct {
		name       string
		used       float64
		mode, want string
	}{
		{"scored ready", 0, modelconfig.UnscoredDrop, scored},
		{"scored depleted", 100, modelconfig.UnscoredDrop, ""},
		{"fallback", 100, modelconfig.UnscoredFallback, unscored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			cfg := testPrefs()
			cfg.Scouts = []string{unscored, scored}
			e.enableRouterConfig(t, snapshotFavouring(map[string]map[string]float64{"glm-5.3-flash": scoreRow(80, 80)}), cfg, func(block *modelconfig.Router) { block.Unscored = tc.mode })
			e.scriptDecider(`{"c":"reasoning","p":0.9}`)
			e.set(func() { e.zaiUsed = tc.used })
			res, err := e.agy.Execute(context.Background(), worker.AgyParams{Prompt: "Explore repo"}, nil)
			if tc.want == "" {
				if err == nil || err.Error() != "No research model selected. No model request was sent." {
					t.Fatalf("dispatch = %+v, %v", res, err)
				}
			} else if err != nil || res.IsError || res.Details["model"] != tc.want {
				t.Fatalf("dispatch = %+v, %v, want %s", res, err, tc.want)
			}
			if tc.mode == modelconfig.UnscoredDrop {
				for _, call := range e.runner.Calls() {
					if slices.Contains(call.Args, unscored) {
						t.Fatalf("dispatched unscored: %+v", call)
					}
				}
			}
		})
	}
}

func TestRouter_NeverDispatchesIneligibleModels(t *testing.T) {
	e := newEnv(t)
	e.fake.AvailableFn = listModels(
		"opencode-go/grok-4.7",
		"ollama-cloud/kimi-k2.7-code",
		"zai/glm-5.3-flash",
		"zai/glm-5.4",
	)
	cfg := testPrefs()
	cfg.Scouts = []string{"opencode-go/grok-4.7", "zai/glm-5.3-flash"}
	cfg.Implementers = []string{"opencode-go/grok-4.7", "ollama-cloud/kimi-k2.7-code"}
	e.enableRouterConfig(t, snapshotFavouring(map[string]map[string]float64{
		"grok-4.7":       scoreRow(99, 99),
		"kimi-k2.7-code": scoreRow(70, 70),
		"glm-5.3-flash":  scoreRow(70, 70),
	}), cfg, nil)
	_ = e.scriptDecider(`{"c":"reasoning","p":0.9}`)
	store := workflow.New(e.agentDir)
	run := store.RunDir("run-elig1")
	write(t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	write(t, filepath.Join(run, "task.md"), "Fix retry\n")
	write(t, filepath.Join(run, "03_plan", "output", "plan.md"), "1. edit retry.go\n")
	e.set(func() {
		e.piResponse = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done."}]}}`
	})
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	ctx := context.Background()

	done, err := e.impl.Execute(ctx, worker.ImplementParams{Prompt: "Only step 1", RunID: "run-elig1"}, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "ollama-cloud/kimi-k2.7-code" {
		t.Fatalf("implement_worker = %+v, want ollama-cloud/kimi-k2.7-code", done)
	}
	for _, call := range e.runner.Calls() {
		if slices.Contains(call.Args, "opencode-go/grok-4.7") {
			t.Fatalf("grok-4.7 must never be dispatched: %+v", call)
		}
	}

	e.runner.Reset()
	explored, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Explore repo"}, nil)
	must(t, err)
	if explored.IsError || explored.Details["model"] != "zai/glm-5.3-flash" {
		t.Fatalf("agy_worker = %+v, want zai/glm-5.3-flash", explored)
	}
	for _, call := range e.runner.Calls() {
		if slices.Contains(call.Args, "opencode-go/grok-4.7") {
			t.Fatalf("grok-4.7 must never be dispatched in agy_worker: %+v", call)
		}
	}

	cfgIneligOnly := testPrefs()
	cfgIneligOnly.Scouts = []string{"opencode-go/grok-4.7"}
	deps := e.deps(cfgIneligOnly, router.NewEscalator(), router.NewClassifier())
	agyOnlyInelig := worker.NewAgyWorker(deps)
	_, err = agyOnlyInelig.Execute(ctx, worker.AgyParams{Prompt: "Explore repo"}, nil)
	if err == nil || err.Error() != "No research model selected. No model request was sent." {
		t.Fatalf("all ineligible scouts err = %v, want no research model error", err)
	}

	e.runner.Reset()
	e.enableRouterConfig(t, snapshotFavouring(map[string]map[string]float64{
		"glm-5.3-flash": scoreRow(70, 70),
	}), cfg, func(block *modelconfig.Router) {
		block.ModelClasses = map[string]string{"zai/glm-5.3-*": "proprietary"}
		block.OpenWeightProviders = []string{"opencode-go", "ollama-cloud", "zai"}
	})
	_, err = e.agy.Execute(ctx, worker.AgyParams{Prompt: "Explore repo"}, nil)
	if err == nil || err.Error() != "No research model selected. No model request was sent." {
		t.Fatalf("all excluded err = %v", err)
	}

	cands := []availability.Candidate{
		{Key: "opencode-go/grok-4.7"},
		{Key: "ollama-cloud/kimi-k2.7-code"},
		{Key: "zai/glm-5.4"},
	}
	kept := worker.DropExcluded(cands, []string{"opencode-go/grok-4.7"})
	ordered := worker.OrderCandidates(kept, []string{"zai/glm-5.4"})
	if len(ordered) != 2 || ordered[0].Key != "zai/glm-5.4" || ordered[1].Key != "ollama-cloud/kimi-k2.7-code" {
		t.Fatalf("ordered = %+v", ordered)
	}
}
