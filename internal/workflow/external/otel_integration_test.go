package external

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func newOtelExternalProvider(t *testing.T) (*sdktrace.TracerProvider, *tracetest.InMemoryExporter) {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
	})
	return tp, exporter
}

func findOtelExternalSpan(t *testing.T, exporter *tracetest.InMemoryExporter, name string) tracetest.SpanStub {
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

func otelExternalAttribute(t *testing.T, span tracetest.SpanStub, key string) attribute.Value {
	t.Helper()
	for _, attr := range span.Attributes {
		if string(attr.Key) == key {
			return attr.Value
		}
	}
	t.Fatalf("span %q has no attribute %q", span.Name, key)
	return attribute.Value{}
}

func TestOtelExternalDriverLeavesToolRecordingToCaller(t *testing.T) {
	tp, exporter := newOtelExternalProvider(t)
	recorder := &testkit.MetricsRecorder{}
	drv := newHelperDriver(t, map[string]string{helperRPCErrorEnv: methodStart}, "5s", adapter.Deps{Metrics: recorder, TracerProvider: tp})
	t.Cleanup(func() { _ = drv.Close() })
	if err := drv.Start(t.Context(), adapter.Brief{Task: "run"}); err == nil {
		t.Fatal("Start() error = nil, want the helper RPC error")
	}
	if err := drv.Resume(t.Context(), adapter.Return{Checkpoint: "cp"}); err != nil {
		t.Fatalf("Resume() error = %v, want nil", err)
	}
	if _, err := drv.Execute(t.Context(), helperToolName, "call-1", json.RawMessage(helperToolArgsJSON), nil); err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	start := findOtelExternalSpan(t, exporter, "endmin.stage "+methodStart)
	if got := otelExternalAttribute(t, start, "endmin.workflow").AsString(); got != helperDriverName {
		t.Fatalf("start span endmin.workflow = %q, want %q", got, helperDriverName)
	}
	if got := otelExternalAttribute(t, start, "endmin.stage").AsString(); got != methodStart {
		t.Fatalf("start span endmin.stage = %q, want %q", got, methodStart)
	}
	if got := otelExternalAttribute(t, start, "endmin.role").AsString(); got != "external" {
		t.Fatalf("start span endmin.role = %q, want %q", got, "external")
	}
	if start.Status.Code != codes.Error {
		t.Fatalf("failed start span status = %v, want codes.Error", start.Status.Code)
	}
	resume := findOtelExternalSpan(t, exporter, "endmin.stage "+methodResume)
	if resume.Status.Code == codes.Error {
		t.Fatalf("resume span status = %v, want no error", resume.Status)
	}
	if records := recorder.ToolRecords(); len(records) != 0 {
		t.Fatalf("Driver.Execute recorded %d tool records, want none because the caller records the tool call", len(records))
	}
	for _, span := range exporter.GetSpans() {
		if strings.HasPrefix(span.Name, "execute_tool ") {
			t.Fatalf("Driver.Execute exported span %q, want no tool span because the caller owns tool tracing", span.Name)
		}
	}
}
