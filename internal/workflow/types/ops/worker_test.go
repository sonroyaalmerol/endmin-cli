package ops

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
)

func TestTechnicianWorkerEmitsStageSpan(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	deps := technicianDeps(func(context.Context, *toolloop.Loop) (spec.StageOutput, error) {
		return spec.StageOutput{Outcome: spec.OutcomeDone, Markdown: "ok"}, nil
	})
	deps.TracerProvider = tp
	p := testParts()
	tool := workerTool(deps, nil, p.kit, p.technician)
	if _, err := tool.Run(t.Context(), technicianTask, nil); err != nil {
		t.Fatal(err)
	}
	want := "endmin.stage " + string(spec.StageOperate)
	spans := exporter.GetSpans()
	for _, span := range spans {
		if span.Name == want {
			return
		}
	}
	names := make([]string, 0, len(spans))
	for _, span := range spans {
		names = append(names, span.Name)
	}
	t.Fatalf("no exported span %q; got %v", want, names)
}

func TestATechniciansOpsExecRefusesAnExtremeChange(t *testing.T) {
	var refusal error
	deps := technicianDeps(func(ctx context.Context, loop *toolloop.Loop) (spec.StageOutput, error) {
		exec := slices.IndexFunc(loop.Tools, func(tool toolloop.Tool) bool { return tool.Name == opstools.ExecName })
		_, refusal = loop.Tools[exec].Run(ctx, json.RawMessage(`{"command":"reboot","why":"restart the host","check":"uptime"}`))
		return spec.StageOutput{Outcome: spec.OutcomeDone, Markdown: "ok"}, nil
	})
	p := testParts()
	if _, err := workerTool(deps, nil, p.kit, p.technician).Run(t.Context(), technicianTask, nil); err != nil {
		t.Fatal(err)
	}
	if refusal == nil || !strings.Contains(refusal.Error(), "too risky for a worker") {
		t.Fatalf("ops_exec answered %v, want the worker gate to refuse a reboot", refusal)
	}
}
