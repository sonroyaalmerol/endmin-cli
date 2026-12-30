package eval_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

var (
	errTurnCap     = errors.New("the turn cap is reached")
	errCostCap     = errors.New("the cost cap is reached")
	errNotAccepted = errors.New("the implementation was not accepted")
	errNotScored   = errors.New("the hidden tests fail")
)

type caps struct {
	turns   int
	dollars float64
	pricing spec.ModelInfoer
}

type meter struct {
	metrics.Recorder
	prices *metrics.Collector
	caps   caps
	stop   context.CancelCauseFunc

	mu          sync.Mutex
	turns       int
	cost        float64
	compactions []metrics.CompactionRecord
}

func (m *meter) RecordCall(ctx context.Context, record metrics.CallRecord) {
	m.prices.RecordCall(ctx, record)
	price, _ := m.prices.EstimateCallCost(record)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.turns++
	m.cost += price.Total
	if m.turns >= m.caps.turns {
		m.stop(errTurnCap)
	}
	if m.cost >= m.caps.dollars {
		m.stop(errCostCap)
	}
}

func (m *meter) RecordCompaction(ctx context.Context, r metrics.CompactionRecord) {
	m.prices.RecordCompaction(ctx, r)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.compactions = append(m.compactions, r)
}

type spent struct {
	tally       metrics.Tally
	elapsed     time.Duration
	turns       int
	cost        float64
	compactions []metrics.CompactionRecord
}

func evaluate(t *testing.T, in implementation, scored task, limit caps) (spent, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	in.live = scored.live
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	m := &meter{Recorder: metrics.Nop(), prices: metrics.NewCollector(metrics.WithPricing(limit.pricing)), caps: limit, stop: stop}
	m.Recorder = m.prices
	ctx = metrics.WithScope(ctx, metrics.CallScope{RunID: "evaluation"})
	in.metrics, in.prompt = m, scored.prompt
	started := time.Now()
	result, err := implementTask(ctx, in)
	m.mu.Lock()
	used := spent{elapsed: time.Since(started), tally: metrics.BuildInsights(m.prices.Events(metrics.CallScope{})).Total, turns: m.turns, cost: m.cost, compactions: m.compactions}
	m.mu.Unlock()
	switch {
	case err != nil:
		return used, errors.Join(context.Cause(ctx), err)
	case !result.OK:
		return used, fmt.Errorf("%w: %s", errNotAccepted, result.Error)
	}
	if err := score(t, in.dir, scored); err != nil {
		return used, fmt.Errorf("%w: %w", errNotScored, err)
	}
	return used, nil
}

type dollarPerToken struct{}

func (dollarPerToken) Info(string, string) (spec.ModelInfo, bool) {
	return spec.ModelInfo{CostIn: 1_000_000}, true
}

func evaluateScripted(t *testing.T, limit caps, reply replyFunc) (spent, error) {
	t.Helper()
	dir, model := scriptedRepository(t, limitFiles)
	model.script(reply)
	return evaluate(t, scriptedImplementation(model.url, dir, ""), regressionTask, limit)
}

var roomyCaps = caps{turns: 10, dollars: 100, pricing: dollarPerToken{}}

func TestAnEvaluationPassesWorkThatSatisfiesTheHiddenTests(t *testing.T) {
	used, err := evaluateScripted(t, roomyCaps, inTurn(t, say(editCall(t, limitFile, clampBody, "\treturn max(lo, min(v, hi))\n")), say(checkCall("")), say(submitDone())))
	if err != nil || used.turns != 3 || used.tally.ToolCalls < 3 || used.tally.Calls != 3 {
		t.Errorf("evaluation = %+v, %v; want a pass in three turns", used, err)
	}
}

func TestAnEvaluationFailsABlockedReport(t *testing.T) {
	_, err := evaluateScripted(t, roomyCaps, inTurn(t, say(testkit.LLMSubmit(doneReport, "blocked"))))
	if !errors.Is(err, errNotAccepted) {
		t.Errorf("evaluation error = %v, want a blocked report not accepted", err)
	}
}

func TestAnEvaluationScoresTheTreeAndNotTheReport(t *testing.T) {
	files := map[string]string{limitFile: strings.Replace(limitFiles[limitFile], clampBody, "\treturn max(lo, min(v, hi-1))\n", 1)}
	dir, model := scriptedRepository(t, files)
	model.script(inTurn(t, say(submitDone())))
	if _, err := evaluate(t, scriptedImplementation(model.url, dir, ""), regressionTask, roomyCaps); !errors.Is(err, errNotScored) {
		t.Errorf("evaluation error = %v, want the hidden tests to fail a done report over wrong code", err)
	}
}

func TestTheTurnCapStopsAnEvaluation(t *testing.T) {
	limit := roomyCaps
	limit.turns = 2
	used, err := evaluateScripted(t, limit, func(int, chatRequest) string { return readCall(limitFile) })
	if !errors.Is(err, errTurnCap) || used.turns != limit.turns {
		t.Errorf("evaluation = %+v, %v; want it stopped by the turn cap at %d turns", used, err, limit.turns)
	}
}

func TestTheCostCapStopsAnEvaluation(t *testing.T) {
	limit := roomyCaps
	limit.dollars = 1
	_, err := evaluateScripted(t, limit, func(int, chatRequest) string { return pricedReadCall() })
	if !errors.Is(err, errCostCap) {
		t.Errorf("evaluation error = %v, want the cost cap once a dollar is spent", err)
	}
}

func pricedReadCall() string {
	return strings.Replace(readCall(limitFile), `{"choices"`, `{"usage":{"prompt_tokens":10},"choices"`, 1)
}

func TestRewriteRequiresAnActualChange(t *testing.T) {
	for _, scored := range []task{regressionTask, unavailableToolTask} {
		if err := score(t, repository(t, scored.files), scored); err == nil {
			t.Errorf("%s passed unchanged", scored.name)
		}
	}
}
func TestScoringDoesNotInheritProviderEnvironment(t *testing.T) {
	t.Setenv("EVAL_CREDENTIAL_SENTINEL", "present")
	scored := task{files: limitFiles, hidden: map[string]string{"limit/env_test.go": `package limit
import ("testing";"os")
func TestEnvironment(t *testing.T){
 if os.Getenv("EVAL_CREDENTIAL_SENTINEL")!="" {t.Fatal("inherited parent credentials")}
}
`}}
	must.OK(t, score(t, repository(t, scored.files), scored))
}
