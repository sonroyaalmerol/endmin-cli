package eval_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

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
	compactions int
}

func (m *meter) RecordCall(_ context.Context, record metrics.CallRecord) {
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

func (m *meter) RecordCompaction(context.Context, metrics.CompactionRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.compactions++
}

type spent struct {
	turns       int
	cost        float64
	compactions int
}

func evaluate(t *testing.T, in implementation, scored task, limit caps) (spent, error) {
	t.Helper()
	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	m := &meter{Recorder: metrics.Nop(), prices: metrics.NewCollector(metrics.WithPricing(limit.pricing)), caps: limit, stop: stop}
	in.metrics, in.prompt = m, scored.prompt
	result, err := implementTask(ctx, in)
	m.mu.Lock()
	used := spent{turns: m.turns, cost: m.cost, compactions: m.compactions}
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
	used, err := evaluateScripted(t, roomyCaps, inTurn(t, say(submitDone())))
	if err != nil || used.turns != 1 {
		t.Errorf("evaluation = %+v, %v; want a pass in one turn", used, err)
	}
}

func TestAnEvaluationFailsABlockedReport(t *testing.T) {
	_, err := evaluateScripted(t, roomyCaps, inTurn(t, say(testkit.LLMSubmit(doneReport, "blocked"))))
	if !errors.Is(err, errNotAccepted) {
		t.Errorf("evaluation error = %v, want a blocked report not accepted", err)
	}
}

func TestAnEvaluationScoresTheTreeAndNotTheReport(t *testing.T) {
	files := map[string]string{limitFile: strings.Replace(limitFiles[limitFile], "return hi", "return lo", 1)}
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
