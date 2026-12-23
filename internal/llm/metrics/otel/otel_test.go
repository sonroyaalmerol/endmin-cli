package otel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type stubRecorder struct {
	calls            int
	retries          int
	failovers        int
	compactions      int
	toolCalls        int
	cacheTransitions int
	events           int
	runInfos         int
}

func (r *stubRecorder) RecordCall(context.Context, metrics.CallRecord) { r.calls++ }
func (r *stubRecorder) RecordRetry(context.Context, metrics.RetryRecord) {
	r.retries++
}
func (r *stubRecorder) RecordFailover(context.Context, metrics.FailoverRecord) {
	r.failovers++
}
func (r *stubRecorder) RecordCompaction(context.Context, metrics.CompactionRecord) {
	r.compactions++
}
func (r *stubRecorder) RecordToolCall(context.Context, metrics.ToolRecord) {
	r.toolCalls++
}
func (r *stubRecorder) RecordCacheTransition(context.Context, metrics.CacheTransition) {
	r.cacheTransitions++
}
func (r *stubRecorder) RecordEvent(context.Context, metrics.HarnessEvent) { r.events++ }
func (r *stubRecorder) RecordRunInfo(context.Context, metrics.RunInfo)    { r.runInfos++ }

func newTestTracerProvider(t *testing.T) (*sdktrace.TracerProvider, *tracetest.InMemoryExporter) {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
	})
	return tp, exporter
}

func findSpan(t *testing.T, exporter *tracetest.InMemoryExporter, name string) tracetest.SpanStub {
	t.Helper()
	spans := exporter.GetSpans()
	for _, span := range spans {
		if span.Name == name {
			return span
		}
	}
	names := make([]string, 0, len(spans))
	for _, span := range spans {
		names = append(names, span.Name)
	}
	t.Fatalf("no span named %q exported; got %v", name, names)
	return tracetest.SpanStub{}
}

func attributesByKey(attrs []attribute.KeyValue) map[attribute.Key]attribute.Value {
	out := make(map[attribute.Key]attribute.Value, len(attrs))
	for _, attr := range attrs {
		out[attr.Key] = attr.Value
	}
	return out
}

func TestRunStageAndModelAndToolSpansNestInOneTrace(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	runCtx, runSpan := StartRunSpan(context.Background(), tp, "run-1", "coding")
	stageCtx, stageSpan := StartStageSpan(runCtx, tp, "coding", "execute", "implementer")
	rec := WrapRecorder(metrics.Nop(), tp)
	rec.RecordCall(stageCtx, metrics.CallRecord{Provider: "anthropic", RequestModel: "claude-sonnet-4", Duration: time.Second})
	rec.RecordToolCall(stageCtx, metrics.ToolRecord{Name: "read_file", Status: metrics.ToolOK, Duration: 100 * time.Millisecond, ResultBytes: 512})
	stageSpan.End()
	runSpan.End()

	run := findSpan(t, exporter, "invoke_agent coding")
	stage := findSpan(t, exporter, "endmin.stage execute")
	call := findSpan(t, exporter, "chat claude-sonnet-4")
	tool := findSpan(t, exporter, "execute_tool read_file")

	if run.Parent.IsValid() {
		t.Fatalf("run span parent = %v, want no parent because it starts the trace", run.Parent)
	}
	if stage.Parent.SpanID() != run.SpanContext.SpanID() {
		t.Fatalf("stage span parent = %v, want the run span %v", stage.Parent.SpanID(), run.SpanContext.SpanID())
	}
	if call.Parent.SpanID() != stage.SpanContext.SpanID() {
		t.Fatalf("chat span parent = %v, want the stage span %v", call.Parent.SpanID(), stage.SpanContext.SpanID())
	}
	if tool.Parent.SpanID() != stage.SpanContext.SpanID() {
		t.Fatalf("tool span parent = %v, want the stage span %v", tool.Parent.SpanID(), stage.SpanContext.SpanID())
	}
	for _, span := range []tracetest.SpanStub{run, stage, call, tool} {
		if span.SpanContext.TraceID() != run.SpanContext.TraceID() {
			t.Fatalf("span %q trace id = %v, want the run trace id %v", span.Name, span.SpanContext.TraceID(), run.SpanContext.TraceID())
		}
	}
}

func TestRunAndStageSpansCarryOperationAndScopeAttributes(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	runCtx, runSpan := StartRunSpan(context.Background(), tp, "run-1", "coding")
	_, stageSpan := StartStageSpan(runCtx, tp, "coding", "execute", "implementer")
	stageSpan.End()
	runSpan.End()

	runAttrs := attributesByKey(findSpan(t, exporter, "invoke_agent coding").Attributes)
	wantRun := map[attribute.Key]attribute.Value{
		"gen_ai.operation.name": attribute.StringValue("invoke_agent"),
		"gen_ai.agent.name":     attribute.StringValue("coding"),
		"endmin.run.id":         attribute.StringValue("run-1"),
	}
	if !reflect.DeepEqual(runAttrs, wantRun) {
		t.Fatalf("run span attributes = %v, want %v", runAttrs, wantRun)
	}
	stageAttrs := attributesByKey(findSpan(t, exporter, "endmin.stage execute").Attributes)
	wantStage := map[attribute.Key]attribute.Value{
		"endmin.workflow": attribute.StringValue("coding"),
		"endmin.stage":    attribute.StringValue("execute"),
		"endmin.role":     attribute.StringValue("implementer"),
	}
	if !reflect.DeepEqual(stageAttrs, wantStage) {
		t.Fatalf("stage span attributes = %v, want %v", stageAttrs, wantStage)
	}
}

func TestEndSpanMarksErrorAndEndsSpan(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	_, span := StartRunSpan(context.Background(), tp, "run-1", "coding")
	EndSpan(span, errors.New("boom"))

	ended := findSpan(t, exporter, "invoke_agent coding")
	if ended.Status.Code != codes.Error || ended.Status.Description != "_OTHER" {
		t.Fatalf("closed span status = %+v, want codes.Error with description %q", ended.Status, "_OTHER")
	}
}

func TestEndSpanClassifiesCanceledError(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	_, span := StartRunSpan(context.Background(), tp, "run-1", "coding")
	EndSpan(span, fmt.Errorf("request failed: %w", context.Canceled))

	ended := findSpan(t, exporter, "invoke_agent coding")
	if ended.Status.Code != codes.Error || ended.Status.Description != "canceled" {
		t.Fatalf("closed span status = %+v, want codes.Error with description %q", ended.Status, "canceled")
	}
}

func TestEndSpanClassifiesTimeoutError(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	_, span := StartRunSpan(context.Background(), tp, "run-1", "coding")
	EndSpan(span, fmt.Errorf("request failed: %w", context.DeadlineExceeded))

	ended := findSpan(t, exporter, "invoke_agent coding")
	if ended.Status.Code != codes.Error || ended.Status.Description != "timeout" {
		t.Fatalf("closed span status = %+v, want codes.Error with description %q", ended.Status, "timeout")
	}
}

func TestEndSpanReportsHTTPStatusWithoutErrorBody(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	_, span := StartRunSpan(context.Background(), tp, "run-1", "coding")
	EndSpan(span, fmt.Errorf("request failed: %w", &llm.HTTPError{Status: http.StatusBadGateway, Body: "secret sk-token"}))

	ended := findSpan(t, exporter, "invoke_agent coding")
	if ended.Status.Code != codes.Error || ended.Status.Description != "502" {
		t.Fatalf("closed span status = %+v, want codes.Error with description %q", ended.Status, "502")
	}
	if strings.Contains(fmt.Sprintf("%+v", ended), "sk-token") {
		t.Fatalf("exported span = %+v, want no HTTP error body", ended)
	}
}

func TestEndSpanEndsSpanWithoutErrorStatus(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	_, span := StartRunSpan(context.Background(), tp, "run-1", "coding")
	EndSpan(span, nil)

	ended := findSpan(t, exporter, "invoke_agent coding")
	if ended.Status.Code != codes.Unset {
		t.Fatalf("closed span status = %+v, want codes.Unset", ended.Status)
	}
}

func TestCallSpanCarriesGenAIAttributesTokensAndDuration(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	rec := WrapRecorder(metrics.Nop(), tp)
	rec.RecordCall(context.Background(), metrics.CallRecord{
		Provider:         "anthropic",
		RequestModel:     "claude-sonnet-4",
		ResponseModel:    "claude-sonnet-4-20260101",
		FinishReason:     "stop",
		PromptTokens:     1000,
		CompletionTokens: 200,
		CacheReadTokens:  400,
		CacheWriteTokens: 300,
		Cost:             spec.CostBreakdown{Total: 0.25},
		Duration:         2 * time.Second,
	})

	span := findSpan(t, exporter, "chat claude-sonnet-4")
	got := attributesByKey(span.Attributes)
	want := map[attribute.Key]attribute.Value{
		"gen_ai.operation.name":                    attribute.StringValue("chat"),
		"gen_ai.provider.name":                     attribute.StringValue("anthropic"),
		"gen_ai.request.model":                     attribute.StringValue("claude-sonnet-4"),
		"gen_ai.response.model":                    attribute.StringValue("claude-sonnet-4-20260101"),
		"gen_ai.response.finish_reasons":           attribute.StringSliceValue([]string{"stop"}),
		"gen_ai.usage.input_tokens":                attribute.Int64Value(1000),
		"gen_ai.usage.output_tokens":               attribute.Int64Value(200),
		"gen_ai.usage.cache_read.input_tokens":     attribute.Int64Value(400),
		"gen_ai.usage.cache_creation.input_tokens": attribute.Int64Value(300),
		"endmin.cost.total_usd":                    attribute.Float64Value(0.25),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("chat span attributes = %v, want %v", got, want)
	}
	if gotDuration := span.EndTime.Sub(span.StartTime); gotDuration != 2*time.Second {
		t.Fatalf("chat span duration = %v, want 2s from the recorded call duration", gotDuration)
	}
}

func TestCallSpanUsesResponseModelWhenRequestModelIsEmpty(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	rec := WrapRecorder(metrics.Nop(), tp)
	rec.RecordCall(context.Background(), metrics.CallRecord{ResponseModel: "claude-sonnet-4", Duration: time.Second})

	findSpan(t, exporter, "chat claude-sonnet-4")
}

func TestCallSpanAttachesFinishReasonsOnlyWhenPresent(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	rec := WrapRecorder(metrics.Nop(), tp)
	rec.RecordCall(context.Background(), metrics.CallRecord{RequestModel: "claude-sonnet-4", FinishReason: "end_turn"})
	rec.RecordCall(context.Background(), metrics.CallRecord{RequestModel: "claude-haiku"})

	withReason := attributesByKey(findSpan(t, exporter, "chat claude-sonnet-4").Attributes)
	if got := withReason["gen_ai.response.finish_reasons"].AsStringSlice(); !reflect.DeepEqual(got, []string{"end_turn"}) {
		t.Fatalf("gen_ai.response.finish_reasons = %v, want [end_turn]", got)
	}
	withoutReason := attributesByKey(findSpan(t, exporter, "chat claude-haiku").Attributes)
	if _, ok := withoutReason["gen_ai.response.finish_reasons"]; ok {
		t.Fatalf("chat span attributes = %v, want no gen_ai.response.finish_reasons when the record has none", withoutReason)
	}
}

func TestCallSpanMarksErrorStatusOnlyForFailedCalls(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	rec := WrapRecorder(metrics.Nop(), tp)
	rec.RecordCall(context.Background(), metrics.CallRecord{RequestModel: "claude-sonnet-4", Error: "upstream 500"})
	rec.RecordCall(context.Background(), metrics.CallRecord{RequestModel: "claude-haiku"})

	failed := findSpan(t, exporter, "chat claude-sonnet-4")
	if failed.Status.Code != codes.Error || failed.Status.Description != "_OTHER" {
		t.Fatalf("failed chat span status = %+v, want codes.Error with description %q", failed.Status, "_OTHER")
	}
	succeeded := findSpan(t, exporter, "chat claude-haiku")
	if succeeded.Status.Code != codes.Unset {
		t.Fatalf("successful chat span status = %+v, want codes.Unset", succeeded.Status)
	}
}

func TestCallSpanReportsStatusCodeWithoutErrorText(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	rec := WrapRecorder(metrics.Nop(), tp)
	rec.RecordCall(context.Background(), metrics.CallRecord{
		RequestModel: "claude-sonnet-4",
		Error:        "upstream 500: secret sk-token",
		StatusCode:   http.StatusInternalServerError,
	})

	failed := findSpan(t, exporter, "chat claude-sonnet-4")
	if failed.Status.Code != codes.Error || failed.Status.Description != "500" {
		t.Fatalf("failed chat span status = %+v, want codes.Error with description %q", failed.Status, "500")
	}
	if strings.Contains(fmt.Sprintf("%+v", failed), "sk-token") {
		t.Fatalf("exported span = %+v, want no error text", failed)
	}
}

type stubPricing map[string]spec.ModelInfo

func (p stubPricing) Info(provider, id string) (spec.ModelInfo, bool) {
	info, ok := p[provider+"/"+id]
	return info, ok
}

func TestCallSpanUsesCollectorPricingWhenRecordHasNoCost(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	model := spec.ModelInfo{CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75}
	collector := metrics.NewCollector(metrics.WithPricing(stubPricing{"anthropic/claude-sonnet-4": model}))
	rec := WrapRecorder(collector, tp)
	rec.RecordCall(context.Background(), metrics.CallRecord{
		Provider:         "anthropic",
		RequestModel:     "claude-sonnet-4",
		PromptTokens:     1000,
		CompletionTokens: 200,
		CacheReadTokens:  400,
		CacheWriteTokens: 300,
	})

	want := model.EstimateCostBreakdown(1000, 200, 400, 300, 0, 0).Total
	got := attributesByKey(findSpan(t, exporter, "chat claude-sonnet-4").Attributes)["endmin.cost.total_usd"]
	if got != attribute.Float64Value(want) {
		t.Fatalf("endmin.cost.total_usd = %v, want %v computed from the collector pricing", got, want)
	}
}

func TestCallSpanOmitsCostWhenCollectorHasNoPriceForModel(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	collector := metrics.NewCollector()
	rec := WrapRecorder(collector, tp)
	rec.RecordCall(context.Background(), metrics.CallRecord{
		Provider:         "anthropic",
		RequestModel:     "claude-sonnet-4",
		PromptTokens:     1000,
		CompletionTokens: 200,
	})

	if _, ok := attributesByKey(findSpan(t, exporter, "chat claude-sonnet-4").Attributes)["endmin.cost.total_usd"]; ok {
		t.Fatalf("chat span has endmin.cost.total_usd for an unpriced model, want the attribute omitted")
	}
}

func TestToolSpanCarriesGenAIAttributesAndDuration(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	rec := WrapRecorder(metrics.Nop(), tp)
	rec.RecordToolCall(context.Background(), metrics.ToolRecord{
		Name: "read_file", Status: metrics.ToolOK, Duration: 250 * time.Millisecond, ResultBytes: 512,
	})

	span := findSpan(t, exporter, "execute_tool read_file")
	got := attributesByKey(span.Attributes)
	want := map[attribute.Key]attribute.Value{
		"gen_ai.operation.name":    attribute.StringValue("execute_tool"),
		"gen_ai.tool.name":         attribute.StringValue("read_file"),
		"endmin.tool.status":       attribute.StringValue(metrics.ToolOK),
		"endmin.tool.result_bytes": attribute.Int64Value(512),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tool span attributes = %v, want %v", got, want)
	}
	if gotDuration := span.EndTime.Sub(span.StartTime); gotDuration != 250*time.Millisecond {
		t.Fatalf("tool span duration = %v, want 250ms from the recorded tool duration", gotDuration)
	}
}

func TestToolSpanMarksErrorStatusOnlyForFailedOrDeniedCalls(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	rec := WrapRecorder(metrics.Nop(), tp)
	rec.RecordToolCall(context.Background(), metrics.ToolRecord{Name: "read_file", Status: metrics.ToolOK})
	rec.RecordToolCall(context.Background(), metrics.ToolRecord{Name: "bash", Status: metrics.ToolError})
	rec.RecordToolCall(context.Background(), metrics.ToolRecord{Name: "write_file", Status: metrics.ToolDenied})

	if status := findSpan(t, exporter, "execute_tool read_file").Status; status.Code != codes.Unset {
		t.Fatalf("ok tool span status = %+v, want codes.Unset", status)
	}
	if status := findSpan(t, exporter, "execute_tool bash").Status; status.Code != codes.Error || status.Description != metrics.ToolError {
		t.Fatalf("errored tool span status = %+v, want codes.Error with description %q", status, metrics.ToolError)
	}
	if status := findSpan(t, exporter, "execute_tool write_file").Status; status.Code != codes.Error || status.Description != metrics.ToolDenied {
		t.Fatalf("denied tool span status = %+v, want codes.Error with description %q", status, metrics.ToolDenied)
	}
}

func BenchmarkRecordCallFailed(b *testing.B) {
	tp := sdktrace.NewTracerProvider()
	defer func() {
		_ = tp.Shutdown(context.Background())
	}()
	rec := WrapRecorder(metrics.Nop(), tp)
	ctx := context.Background()
	record := metrics.CallRecord{
		Provider:     "anthropic",
		RequestModel: "claude-sonnet-4",
		Error:        "llm: http 500: upstream failed",
		StatusCode:   http.StatusInternalServerError,
		Duration:     time.Second,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec.RecordCall(ctx, record)
	}
}

func TestWrapRecorderForwardsEveryRecordToBase(t *testing.T) {
	tp, _ := newTestTracerProvider(t)
	base := &stubRecorder{}
	rec := WrapRecorder(base, tp)
	ctx := context.Background()
	rec.RecordCall(ctx, metrics.CallRecord{})
	rec.RecordRetry(ctx, metrics.RetryRecord{})
	rec.RecordFailover(ctx, metrics.FailoverRecord{})
	rec.RecordCompaction(ctx, metrics.CompactionRecord{})
	rec.RecordToolCall(ctx, metrics.ToolRecord{Name: "bash"})
	rec.RecordCacheTransition(ctx, metrics.CacheTransition{})
	rec.RecordEvent(ctx, metrics.HarnessEvent{Kind: metrics.EventCheck})
	rec.RecordRunInfo(ctx, metrics.RunInfo{})

	want := stubRecorder{calls: 1, retries: 1, failovers: 1, compactions: 1, toolCalls: 1, cacheTransitions: 1, events: 1, runInfos: 1}
	if *base != want {
		t.Fatalf("base recorder = %+v, want %+v after forwarding every method", *base, want)
	}
}

func TestWrapRecorderDoesNotNestSameTracerProvider(t *testing.T) {
	tp, exporter := newTestTracerProvider(t)
	first := WrapRecorder(metrics.Nop(), tp)
	second := WrapRecorder(first, tp)
	if second != first {
		t.Fatalf("WrapRecorder(WrapRecorder(base)) = %T, want the existing recorder so nested wiring emits one span", second)
	}
	second.RecordCall(context.Background(), metrics.CallRecord{RequestModel: "m"})
	if got := len(exporter.GetSpans()); got != 1 {
		t.Fatalf("spans = %d, want 1 from nested WrapRecorder calls with the same provider", got)
	}
}

func TestWrapRecorderReturnsBaseWhenNoTracerProviderConfigured(t *testing.T) {
	base := &stubRecorder{}
	for _, tp := range []trace.TracerProvider{nil, noop.NewTracerProvider()} {
		if got := WrapRecorder(base, tp); got != base {
			t.Fatalf("WrapRecorder(base, %T) = %T, want base unchanged so no-op tracing has no overhead", tp, got)
		}
	}
}

func TestSetupReturnsNoopWhenOTLPEndpointUnconfigured(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	tp, shutdown, err := Setup(context.Background())
	if err != nil {
		t.Fatalf("Setup() error = %v, want nil without an OTLP endpoint", err)
	}
	if !IsNoop(tp) {
		t.Fatalf("Setup() provider = %T, want a no-op provider without an OTLP endpoint", tp)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown() error = %v, want nil for the no-op provider", err)
	}
}

func TestSetupReturnsNoopWhenSDKDisabled(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "true")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://127.0.0.1:4318/v1/traces")
	tp, shutdown, err := Setup(context.Background())
	if err != nil {
		t.Fatalf("Setup() error = %v, want nil when OTEL_SDK_DISABLED is true", err)
	}
	if !IsNoop(tp) {
		t.Fatalf("Setup() provider = %T, want a no-op provider when OTEL_SDK_DISABLED is true", tp)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown() error = %v, want nil when OTEL_SDK_DISABLED is true", err)
	}
}

type traceRequest struct {
	path string
	body []byte
}

func newTraceServer(t *testing.T) (*httptest.Server, func() []traceRequest) {
	t.Helper()
	var mu sync.Mutex
	var requests []traceRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mu.Lock()
		requests = append(requests, traceRequest{path: r.URL.Path, body: body})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server, func() []traceRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]traceRequest(nil), requests...)
	}
}

func TestSetupExportsSpansToOTLPEndpoint(t *testing.T) {
	server, requests := newTraceServer(t)
	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	tp, shutdown, err := Setup(context.Background())
	if err != nil {
		t.Fatalf("Setup() error = %v, want nil when an OTLP endpoint is configured", err)
	}
	if IsNoop(tp) {
		t.Fatalf("Setup() provider = %T, want a live provider when an OTLP endpoint is configured", tp)
	}
	_, span := tp.Tracer("setup-test").Start(context.Background(), "setup.endpoint.span")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Fatalf("shutdown() error = %v, want the SDK provider to flush and stop cleanly", err)
	}
	got := requests()
	if len(got) != 1 {
		t.Fatalf("OTLP server received %d requests, want 1 export from shutdown", len(got))
	}
	if got[0].path != "/v1/traces" {
		t.Fatalf("OTLP export path = %q, want %q", got[0].path, "/v1/traces")
	}
	if !bytes.Contains(got[0].body, []byte("setup.endpoint.span")) {
		t.Fatalf("OTLP export body does not contain span name %q", "setup.endpoint.span")
	}
	if !bytes.Contains(got[0].body, []byte("endmin")) {
		t.Fatalf("OTLP export body does not contain service name %q", "endmin")
	}
}

func TestSetupExportsSpansToTracesEndpoint(t *testing.T) {
	server, requests := newTraceServer(t)
	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", server.URL+"/v1/traces")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	tp, shutdown, err := Setup(context.Background())
	if err != nil {
		t.Fatalf("Setup() error = %v, want nil when a traces endpoint is configured", err)
	}
	if IsNoop(tp) {
		t.Fatalf("Setup() provider = %T, want a live provider when a traces endpoint is configured", tp)
	}
	_, span := tp.Tracer("setup-test").Start(context.Background(), "setup.traces.span")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Fatalf("shutdown() error = %v, want the SDK provider to flush and stop cleanly", err)
	}
	got := requests()
	if len(got) != 1 {
		t.Fatalf("OTLP server received %d requests, want 1 export from shutdown", len(got))
	}
	if got[0].path != "/v1/traces" {
		t.Fatalf("OTLP export path = %q, want %q", got[0].path, "/v1/traces")
	}
	if !bytes.Contains(got[0].body, []byte("setup.traces.span")) {
		t.Fatalf("OTLP export body does not contain span name %q", "setup.traces.span")
	}
	if !bytes.Contains(got[0].body, []byte("endmin")) {
		t.Fatalf("OTLP export body does not contain service name %q", "endmin")
	}
}
