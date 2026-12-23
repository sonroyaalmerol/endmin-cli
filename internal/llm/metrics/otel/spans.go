package otel

import (
	"context"
	"errors"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	tracerName = "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"

	operationInvokeAgent = "invoke_agent"
	operationChat        = "chat"
	operationExecuteTool = "execute_tool"

	attrOperationName       = attribute.Key("gen_ai.operation.name")
	attrAgentName           = attribute.Key("gen_ai.agent.name")
	attrRunID               = attribute.Key("endmin.run.id")
	attrWorkflow            = attribute.Key("endmin.workflow")
	attrStage               = attribute.Key("endmin.stage")
	attrRole                = attribute.Key("endmin.role")
	attrProviderName        = attribute.Key("gen_ai.provider.name")
	attrRequestModel        = attribute.Key("gen_ai.request.model")
	attrResponseModel       = attribute.Key("gen_ai.response.model")
	attrFinishReasons       = attribute.Key("gen_ai.response.finish_reasons")
	attrInputTokens         = attribute.Key("gen_ai.usage.input_tokens")
	attrOutputTokens        = attribute.Key("gen_ai.usage.output_tokens")
	attrCacheReadTokens     = attribute.Key("gen_ai.usage.cache_read.input_tokens")
	attrCacheCreationTokens = attribute.Key("gen_ai.usage.cache_creation.input_tokens")
	attrCostTotal           = attribute.Key("endmin.cost.total_usd")
	attrToolName            = attribute.Key("gen_ai.tool.name")
	attrToolStatus          = attribute.Key("endmin.tool.status")
	attrToolResultBytes     = attribute.Key("endmin.tool.result_bytes")
)

func StartRunSpan(ctx context.Context, tp trace.TracerProvider, runID, workflowType string) (context.Context, trace.Span) {
	return tracer(tp).Start(ctx, operationInvokeAgent+" "+workflowType, trace.WithAttributes(
		attrOperationName.String(operationInvokeAgent),
		attrAgentName.String(workflowType),
		attrRunID.String(runID),
	))
}

func StartStageSpan(ctx context.Context, tp trace.TracerProvider, workflowType, stage, role string) (context.Context, trace.Span) {
	return tracer(tp).Start(ctx, "endmin.stage "+stage, trace.WithAttributes(
		attrWorkflow.String(workflowType),
		attrStage.String(stage),
		attrRole.String(role),
	))
}

func EndSpan(span trace.Span, err error) {
	if err != nil {
		span.SetStatus(codes.Error, errorClass(err))
	}
	span.End()
}

func errorClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	var httpErr interface {
		error
		HTTPStatusCode() int
	}
	if errors.As(err, &httpErr) {
		return statusDescription(httpErr.HTTPStatusCode())
	}
	return statusDescription(0)
}

func statusDescription(status int) string {
	if status > 0 {
		return strconv.Itoa(status)
	}
	return "_OTHER"
}

func WrapRecorder(base metrics.Recorder, tp trace.TracerProvider) metrics.Recorder {
	if IsNoop(tp) {
		return base
	}
	if existing, ok := base.(spanRecorder); ok && existing.tp == tp {
		return base
	}
	return spanRecorder{base: metrics.OrNop(base), tp: tp}
}

type spanRecorder struct {
	base metrics.Recorder
	tp   trace.TracerProvider
}

type callPricer interface {
	EstimateCallCost(metrics.CallRecord) (spec.CostBreakdown, bool)
}

func (r spanRecorder) RecordCall(ctx context.Context, rec metrics.CallRecord) {
	r.base.RecordCall(ctx, rec)
	cost, priced := rec.Cost, rec.Cost != (spec.CostBreakdown{})
	if !priced {
		if pricer, ok := r.base.(callPricer); ok {
			cost, priced = pricer.EstimateCallCost(rec)
		}
	}
	model := rec.RequestModel
	if model == "" {
		model = rec.ResponseModel
	}
	attrs := []attribute.KeyValue{
		attrOperationName.String(operationChat),
		attrProviderName.String(rec.Provider),
		attrRequestModel.String(rec.RequestModel),
		attrResponseModel.String(rec.ResponseModel),
		attrInputTokens.Int64(rec.PromptTokens),
		attrOutputTokens.Int64(rec.CompletionTokens),
		attrCacheReadTokens.Int64(rec.CacheReadTokens),
		attrCacheCreationTokens.Int64(rec.CacheWriteTokens),
	}
	if priced {
		attrs = append(attrs, attrCostTotal.Float64(cost.Total))
	}
	if rec.FinishReason != "" {
		attrs = append(attrs, attrFinishReasons.StringSlice([]string{rec.FinishReason}))
	}
	now := time.Now()
	_, span := tracer(r.tp).Start(ctx, operationChat+" "+model,
		trace.WithTimestamp(now.Add(-rec.Duration)),
		trace.WithAttributes(attrs...),
	)
	if rec.Error != "" {
		span.SetStatus(codes.Error, statusDescription(rec.StatusCode))
	}
	span.End(trace.WithTimestamp(now))
}

func (r spanRecorder) RecordRetry(ctx context.Context, rec metrics.RetryRecord) {
	r.base.RecordRetry(ctx, rec)
}

func (r spanRecorder) RecordFailover(ctx context.Context, rec metrics.FailoverRecord) {
	r.base.RecordFailover(ctx, rec)
}

func (r spanRecorder) RecordCompaction(ctx context.Context, rec metrics.CompactionRecord) {
	r.base.RecordCompaction(ctx, rec)
}

func (r spanRecorder) RecordToolCall(ctx context.Context, rec metrics.ToolRecord) {
	r.base.RecordToolCall(ctx, rec)
	now := time.Now()
	_, span := tracer(r.tp).Start(ctx, operationExecuteTool+" "+rec.Name,
		trace.WithTimestamp(now.Add(-rec.Duration)),
		trace.WithAttributes(
			attrOperationName.String(operationExecuteTool),
			attrToolName.String(rec.Name),
			attrToolStatus.String(rec.Status),
			attrToolResultBytes.Int64(rec.ResultBytes),
		),
	)
	if rec.Status == metrics.ToolError || rec.Status == metrics.ToolDenied {
		span.SetStatus(codes.Error, rec.Status)
	}
	span.End(trace.WithTimestamp(now))
}

func (r spanRecorder) RecordCacheTransition(ctx context.Context, rec metrics.CacheTransition) {
	r.base.RecordCacheTransition(ctx, rec)
}

func (r spanRecorder) RecordEvent(ctx context.Context, rec metrics.HarnessEvent) {
	r.base.RecordEvent(ctx, rec)
}

func (r spanRecorder) RecordRunInfo(ctx context.Context, rec metrics.RunInfo) {
	r.base.RecordRunInfo(ctx, rec)
}

func tracer(tp trace.TracerProvider) trace.Tracer {
	if tp == nil {
		tp = noop.NewTracerProvider()
	}
	return tp.Tracer(tracerName)
}
