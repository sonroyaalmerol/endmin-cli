package inprocess

import (
	"context"
	"reflect"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
)

func TestToolKind(t *testing.T) {
	cases := map[string]string{
		"read":             acp.ToolKindRead,
		"read_file":        acp.ToolKindRead,
		"workflow_read":    acp.ToolKindRead,
		"ls":               acp.ToolKindSearch,
		"glob_files":       acp.ToolKindSearch,
		"grep_search":      acp.ToolKindSearch,
		"codegraph_search": acp.ToolKindSearch,
		"edit":             acp.ToolKindEdit,
		"write":            acp.ToolKindEdit,
		"apply_patch":      acp.ToolKindEdit,
		"bash":             acp.ToolKindExecute,
		"web_fetch":        acp.ToolKindFetch,
		"web_search":       acp.ToolKindSearch,
		"unknown_tool":     acp.ToolKindOther,
		"":                 acp.ToolKindOther,
	}
	for name, want := range cases {
		if got := toolKind(name); got != want {
			t.Fatalf("toolKind(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestRecordToolCallEmitsExecuteToolSpan(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
	})
	s := &session{
		id:      "session-1",
		runID:   "run-1",
		model:   "test/model",
		metrics: otelmetrics.WrapRecorder(metrics.Nop(), tp),
	}
	const text = "the note contents"
	s.recordToolCall(context.Background(), llm.ToolCall{Name: "read_file"}, metrics.ToolOK, time.Now(), text)

	spans := exporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1 execute_tool span from recordToolCall", len(spans))
	}
	if spans[0].Name != "execute_tool read_file" {
		t.Fatalf("span name = %q, want %q", spans[0].Name, "execute_tool read_file")
	}
	got := make(map[attribute.Key]attribute.Value, len(spans[0].Attributes))
	for _, attr := range spans[0].Attributes {
		got[attr.Key] = attr.Value
	}
	want := map[attribute.Key]attribute.Value{
		"gen_ai.operation.name":    attribute.StringValue("execute_tool"),
		"gen_ai.tool.name":         attribute.StringValue("read_file"),
		"endmin.tool.status":       attribute.StringValue(metrics.ToolOK),
		"endmin.tool.result_bytes": attribute.Int64Value(int64(len(text))),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tool span attributes = %v, want %v", got, want)
	}
}
