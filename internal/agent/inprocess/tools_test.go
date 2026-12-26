package inprocess

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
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
		"run_program":      acp.ToolKindExecute,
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

type listingServer []mcp.Tool

func (s listingServer) Tools() []mcp.Tool { return s }

func (listingServer) Call(context.Context, string, json.RawMessage, func(string)) (mcp.Result, error) {
	return mcp.Result{}, nil
}

func TestAServersToolDescriptionReachesTheModelUnrendered(t *testing.T) {
	const written = `Keep {{tool "no_such_tool"}} as written.`
	server := listingServer{{Name: "quote", Description: written, InputSchema: json.RawMessage(`{"type":"object"}`)}}
	a := newAgent(APIOptions{Dial: func(ctx context.Context, _ acp.McpServer, _ string) (io.ReadCloser, io.WriteCloser, func() error, error) {
		requests, toServer := io.Pipe()
		fromServer, responses := io.Pipe()
		served := make(chan error, 1)
		go func() {
			served <- mcp.Serve(ctx, requests, responses, server, mcp.ServerInfo{Name: "fixture", Version: "1"})
		}()
		return fromServer, toServer, func() error { return errors.Join(toServer.Close(), <-served, fromServer.Close()) }, nil
	}})
	params, err := json.Marshal(acp.NewSessionParams{Cwd: t.TempDir(), McpServers: []acp.McpServer{{Name: "fixture", Command: "fixture"}}})
	if err != nil {
		t.Fatal(err)
	}
	opened, rpcErr := a.newSession(t.Context(), params)
	if rpcErr != nil {
		t.Fatalf("new session: %v", rpcErr)
	}
	s := a.session(opened.(acp.NewSessionResult).SessionID)
	defer func() {
		for _, connection := range s.servers {
			if err := connection.close(); err != nil {
				t.Error(err)
			}
		}
	}()
	if len(s.toolList) != 1 {
		t.Fatalf("tools = %d; want the server's one", len(s.toolList))
	}
	description := s.toolList[0].Description
	if got := description.String(); got != written {
		t.Fatalf("description = %q; want %q untemplated, the server wrote it", got, written)
	}
	if sources := description.Sources(); len(sources) != 0 {
		t.Fatalf("description sources = %d; want 0, the harness did not write it", len(sources))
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
