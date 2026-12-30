package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

var (
	errStalled  = errors.New("the run went idle without finishing")
	errRunEnded = errors.New("the run ended without being done")
	errTimeCap  = errors.New("the time cap is reached")
)

// A variant is the coding workflow with one part of it changed.
type variant struct {
	name     string
	entry    string
	settings map[string]string
	oneModel bool
}

var variants = []variant{
	{name: "full"},
	{name: "no-planning", entry: "execute"},
	{name: "no-pass-review", settings: map[string]string{coding.PassReviewSetting: "false"}},
	{name: "single-model", oneModel: true},
}

// config is models for the variant: with one model, the lead does every
// role but the reviewer's, which the harness keeps apart from the author.
func (v variant) config(models spec.ModelConfig) spec.ModelConfig {
	if !v.oneModel {
		return models
	}
	lead := models.Roles[spec.CodingOrchestrator]
	models.Roles = maps.Clone(models.Roles)
	for _, role := range spec.AllRoles {
		if role != spec.Reviewer {
			models.Roles[role] = lead
		}
	}
	delete(models.Roles, spec.PassReviewer)
	return models
}

type pipeline struct {
	variant variant
	models  spec.ModelConfig
	keys    map[string]string
	env     []string
	dir     string
	prompt  string
	limit   caps
	elapsed time.Duration
}

type pipelineResult struct {
	outcome string
	tally   metrics.Tally
	reviews map[string]int64
	elapsed time.Duration
}

// runPipeline has the whole coding workflow do prompt in dir, with no one
// there to answer it, and waits until the run is over.
func runPipeline(t *testing.T, p pipeline) (pipelineResult, error) {
	t.Helper()
	agentDir := t.TempDir()
	store, err := settings.Open(agentDir)
	must.OK(t, err)
	defer func() { must.OK(t, store.Close()) }()
	doc, err := json.Marshal(p.variant.config(p.models))
	must.OK(t, err)
	must.OK(t, store.SetModelConfig(doc))
	must.OK(t, store.Set("memory.learn", "false"))
	for key, value := range p.variant.settings {
		must.OK(t, store.Set(key, value))
	}
	for provider, key := range p.keys {
		must.OK(t, store.SetSecret(settings.ProviderSecretName(provider), key))
	}
	collector := metrics.NewCollector(metrics.WithPricing(p.limit.pricing), metrics.WithMaxEvents(1<<20))
	c, err := core.New(core.WithAgentDir(agentDir), core.WithSettings(store), core.WithEnv(p.env), core.WithMetrics(collector),
		core.WithoutInstalls(), core.WithoutAntigravity(), core.WithoutACP(), core.WithLogger(slog.New(slog.NewTextHandler(testLog{t}, &slog.HandlerOptions{Level: slog.LevelWarn}))))
	must.OK(t, err)
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
		defer cancel()
		must.OK(t, c.Close(ctx))
	}()
	started := time.Now()
	run, err := c.StartRun(t.Context(), core.Task{WorkflowType: core.TypeCoding, Entry: p.variant.entry, Text: p.prompt, Cwd: p.dir})
	if err != nil {
		return pipelineResult{}, err
	}
	outcome, err := awaitRun(run, collector, p.limit, started.Add(p.elapsed))
	if err != nil {
		logLastEvents(t, run)
	}
	insights := metrics.BuildInsights(collector.Events(metrics.CallScope{}))
	result := pipelineResult{outcome: outcome, tally: insights.Total, reviews: map[string]int64{}, elapsed: time.Since(started)}
	for _, event := range insights.Events {
		if event.Kind == metrics.EventReview || event.Kind == metrics.EventFindings {
			result.reviews[event.Subject] += event.Count
		}
	}
	return result, err
}

const (
	pollEvery = 200 * time.Millisecond
	// idleFor is how long a run may do nothing before it counts as stalled.
	idleFor = 20 * time.Second
)

func awaitRun(run *core.Run, collector *metrics.Collector, limit caps, deadline time.Time) (string, error) {
	idle := time.Time{}
	for ; ; time.Sleep(pollEvery) {
		events := collector.Events(metrics.CallScope{})
		if outcome, ended := finishedAs(events); ended {
			if outcome != string(spec.OutcomeDone) {
				return outcome, fmt.Errorf("%w: %s", errRunEnded, outcome)
			}
			return outcome, nil
		}
		used := metrics.BuildInsights(events).Total
		switch {
		case used.Calls >= int64(limit.turns):
			return "", errTurnCap
		case used.CostUSD >= limit.dollars:
			return "", errCostCap
		case time.Now().After(deadline):
			return "", errTimeCap
		case run.Busy():
			idle = time.Time{}
		case idle.IsZero():
			idle = time.Now()
		case time.Since(idle) > idleFor:
			return "", errStalled
		}
	}
}

func finishedAs(events []metrics.Envelope) (string, bool) {
	for _, event := range metrics.BuildInsights(events).Events {
		if event.Kind == metrics.EventRunFinished {
			return event.Subject, true
		}
	}
	return "", false
}

// lastEvents is how much of a run that did not finish the log shows.
const lastEvents = 40

func logLastEvents(t *testing.T, run *core.Run) {
	t.Helper()
	events, sub := run.Attach()
	sub.Unsubscribe()
	for _, event := range events[max(0, len(events)-lastEvents):] {
		data, err := json.Marshal(event.Data)
		if err != nil {
			data = []byte(err.Error())
		}
		t.Logf("%s %.600s", event.Type, data)
	}
}

type testLog struct{ t *testing.T }

func (l testLog) Write(line []byte) (int, error) {
	l.t.Logf("%s", line)
	return len(line), nil
}

const chatReply = `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`

const leadHandoff = "## Findings\nlimit.Clamp clamps by hand.\n\n## Evidence\nlimit/limit.go:3\n\n## Open questions\nNone.\n\n## Approach\nUse min and max.\n\n## Alternatives\nNone.\n\n## Decisions\nUse the built-in functions.\n\n" +
	"## Acceptance criteria\nEvery test passes.\n\n## Steps\n1. Rewrite Clamp in limit/limit.go with min and max.\n\n## Verification\ngo test ./...\n\n## Risks\nNone.\n\n" +
	"## Changes\nRewrote Clamp.\n\n## Checks\ngo test ./... passed.\n\n## Deviations\nlimit/limit.go changed for the rewrite itself.\n\n## Remaining risks\nNone.\n\n## Commits\n- Rewrite Clamp | limit/limit.go\n"

// scriptedPipeline answers every role of the workflow for the Clamp rewrite.
func scriptedPipeline(t *testing.T, edit func() string) replyFunc {
	var implemented atomic.Bool
	return func(_ int, request chatRequest) string {
		done := request.lastToolText() != ""
		switch {
		case request.offers("workflow_handoff"):
			if strings.HasPrefix(request.lastToolText(), "Handoff saved") {
				return chatReply
			}
			if strings.Contains(request.text("user"), "Endmin Execute (") {
				if !implemented.Swap(true) {
					return call("implement_worker", `{"prompt":"Rewrite Clamp in limit/limit.go with min and max."}`)
				}
				return handoffCall(t, "done")
			}
			return handoffCall(t, "advance")
		case request.offers("write"):
			if !done {
				return edit()
			}
			if !strings.Contains(request.lastToolText(), "test") {
				return checkCall("")
			}
			return submitDone()
		case request.offers("review_diff"):
			if !done {
				return call("review_diff", `{"offset":1}`)
			}
			return testkit.LLMSubmit("## Verdict\napprove\n\n## Findings\nlimit/limit.go clamps as before.", "approve")
		case request.offers("submit_output"):
			return testkit.LLMSubmitValue("## Findings\nSee limit/limit.go:3.", "advance", `{"paths":[{"path":"limit/limit.go"}]}`)
		}
		return chatReply
	}
}

func handoffCall(t *testing.T, outcome string) string {
	t.Helper()
	arguments, err := json.Marshal(map[string]string{"markdown": leadHandoff, "outcome": outcome})
	must.OK(t, err)
	return call("workflow_handoff", string(arguments))
}

func TestEveryVariantDrivesTheWorkflowToAScoredEnd(t *testing.T) {
	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			dir, model := scriptedRepository(t, limitFiles)
			model.script(scriptedPipeline(t, func() string {
				return editCall(t, limitFile, clampBody, "\treturn max(lo, min(v, hi))\n")
			}))
			_, env, err := evaluationEnv(t.Context(), dir, false)
			must.OK(t, err)
			models := spec.ModelConfig{Providers: map[string]spec.Provider{}, Roles: map[spec.Role][]string{}}
			for i, role := range spec.AllRoles {
				provider := []string{"zai", "custom"}[i%2]
				models.Providers[provider] = spec.Provider{BaseURL: model.url, Tools: spec.BoolPtr(true)}
				models.Roles[role] = []string{provider + "/" + string(role)}
			}
			models.Roles[spec.CodingOrchestrator] = []string{"zai/lead"}
			result, err := runPipeline(t, pipeline{
				variant: v, models: models, env: env, dir: dir, prompt: regressionTask.prompt, elapsed: 2 * time.Minute,
				keys:  map[string]string{"zai": testkit.TestKey, "custom": testkit.TestKey},
				limit: caps{turns: 200, dollars: 1e9, pricing: dollarPerToken{}},
			})
			if err != nil {
				for _, request := range model.seen() {
					t.Logf("%s was told %.300q", request.Model, request.lastToolText())
				}
				t.Fatalf("result = %+v, %v; want the run done", result, err)
			}
			must.OK(t, score(t, dir, regressionTask))

			asked := map[string]bool{}
			stages := ""
			for _, request := range model.seen() {
				asked[request.Model] = true
				stages += request.text("user")
			}
			if planned := strings.Contains(stages, "Endmin Plan ("); planned == (v.entry != "") {
				t.Errorf("planned = %t, want the planning stages left out only by their variant", planned)
			}
			if v.oneModel != (len(asked) <= 2) {
				t.Errorf("models asked = %v", slices.Collect(maps.Keys(asked)))
			}
			passes := result.reviews[metrics.ReviewSubject(metrics.ReviewPass, "approve")]
			if (passes == 0) != (v.settings != nil) || result.reviews[metrics.ReviewSubject(metrics.ReviewFinal, "approve")] != 1 {
				t.Errorf("reviews = %v, want one at the end, and of the pass unless turned off", result.reviews)
			}
		})
	}
}
