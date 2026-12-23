package core

import (
	"context"
	"math"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type otelRuntimePricing struct{}

func (otelRuntimePricing) Info(provider, id string) (spec.ModelInfo, bool) {
	if provider == "test" && id == "model" {
		return spec.ModelInfo{CostIn: 1, CostOut: 2}, true
	}
	return spec.ModelInfo{}, false
}

func TestOtelRuntimeRecorderPricesChatSpan(t *testing.T) {
	const (
		inputTokens  = 1000
		outputTokens = 1000
	)
	tp, exporter := newOtelTestProvider(t)
	m := &runtimeManager{
		core: &Core{
			metrics:        metrics.NewCollector(metrics.WithPricing(otelRuntimePricing{})),
			tracerProvider: tp,
		},
	}
	m.setScope(func() metrics.CallScope { return metrics.CallScope{RunID: "run-1"} })
	m.recorder().RecordCall(context.Background(), metrics.CallRecord{
		Provider:         "test",
		RequestModel:     "model",
		PromptTokens:     inputTokens,
		CompletionTokens: outputTokens,
	})
	span := findOtelSpan(t, exporter, "chat model")
	cost := otelSpanAttribute(t, span, "endmin.cost.total_usd").AsFloat64()
	want := spec.ModelInfo{CostIn: 1, CostOut: 2}.EstimateCost(inputTokens, outputTokens, 0, 0)
	if cost <= 0 || math.Abs(cost-want) > 1e-9 {
		t.Fatalf("chat span endmin.cost.total_usd = %v, want %v priced from the collector's model rates", cost, want)
	}
}
