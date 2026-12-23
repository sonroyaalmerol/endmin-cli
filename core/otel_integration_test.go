package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/driver"
	declspec "github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/spec"
)

type otelWorkspaceHost struct {
	spec.Host
	dir string
}

func (h otelWorkspaceHost) Cwd() string            { return h.dir }
func (h otelWorkspaceHost) Current() *spec.Current { return nil }

func newOtelTestProvider(t *testing.T) (*sdktrace.TracerProvider, *tracetest.InMemoryExporter) {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
	})
	return tp, exporter
}

func findOtelSpan(t *testing.T, exporter *tracetest.InMemoryExporter, name string) tracetest.SpanStub {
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

func otelSpanAttribute(t *testing.T, span tracetest.SpanStub, key string) attribute.Value {
	t.Helper()
	for _, attr := range span.Attributes {
		if string(attr.Key) == key {
			return attr.Value
		}
	}
	t.Fatalf("span %q has no attribute %q", span.Name, key)
	return attribute.Value{}
}

func spansWithPrefix(exporter *tracetest.InMemoryExporter, prefix string) []tracetest.SpanStub {
	var out []tracetest.SpanStub
	for _, span := range exporter.GetSpans() {
		if strings.HasPrefix(span.Name, prefix) {
			out = append(out, span)
		}
	}
	return out
}

func TestOtelCoreRunEmitsRunModelAndToolSpans(t *testing.T) {
	const (
		inputTokens      = 1000
		cachedTokens     = 400
		completionTokens = 200
		readTool         = toolloop.ReadFileToolName
	)
	binDir := testkit.WriteAgyStub(t)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	tp, exporter := newOtelTestProvider(t)
	workspace := testkit.GitRepo(t)
	if err := os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("the bridge tool ran"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeHost := testkit.NewACPHost()
	var bridgeErrs testkit.Errors
	hookDone := make(chan struct{})
	var once sync.Once
	fakeHost.SetScript(testkit.Script{
		Delay: 5 * time.Millisecond,
		Usage: &acp.PromptUsage{InputTokens: inputTokens, CachedReadTokens: cachedTokens, OutputTokens: completionTokens},
		PromptHook: func(ctx context.Context, _ acp.PromptParams) {
			once.Do(func() {
				defer close(hookDone)
				path, token, ok := testkit.BridgeFrom(fakeHost.Fake().NewSessions())
				if !ok {
					bridgeErrs.Add(fmt.Errorf("the home session has no workflow bridge"))
					return
				}
				var dialer net.Dialer
				conn, err := dialer.DialContext(ctx, base.BridgeNetwork(path), path)
				if err != nil {
					bridgeErrs.Add(err)
					return
				}
				if _, err := fmt.Fprintln(conn, token); err != nil {
					_ = conn.Close()
					bridgeErrs.Add(err)
					return
				}
				client := mcp.NewConn(ctx, conn, conn, mcp.ServerInfo{Name: "otel-test", Version: "1"})
				defer func() { _ = client.Close() }()
				if err := client.Initialize(ctx); err != nil {
					bridgeErrs.Add(err)
					return
				}
				args, err := json.Marshal(struct {
					Path string `json:"path"`
				}{Path: "note.txt"})
				if err != nil {
					bridgeErrs.Add(err)
					return
				}
				result, err := client.CallTool(ctx, readTool, args)
				if err != nil {
					bridgeErrs.Add(err)
					return
				}
				if result.IsError {
					bridgeErrs.Add(fmt.Errorf("%s through the bridge: %s", readTool, result.Text))
				}
			})
		},
	})
	c, _ := newScratchCore(t, WithTracerProvider(tp), WithStarter(fakeHost.Starter()), WithModel("antigravity/next"))
	run, err := c.StartRun(context.Background(), Task{Text: "hello", Cwd: workspace})
	if err != nil {
		t.Fatal(err)
	}
	runID := run.ID()
	testkit.WaitFor(t, 10*time.Second, func() bool {
		select {
		case <-hookDone:
			return true
		default:
			return false
		}
	}, "the home turn to call the bridge tool")
	if err := bridgeErrs.First(); err != nil {
		t.Fatalf("bridge tool call failed: %v", err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool {
		return len(spansWithPrefix(exporter, "chat ")) > 0 && len(spansWithPrefix(exporter, "execute_tool "+readTool)) == 1
	}, "the home turn's chat and tool spans")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Close(ctx); err != nil {
		t.Fatalf("Close() error = %v, want nil", err)
	}
	span := findOtelSpan(t, exporter, "invoke_agent "+TypeHome)
	if got := otelSpanAttribute(t, span, "endmin.run.id").AsString(); got != runID {
		t.Fatalf("run span endmin.run.id = %q, want %q", got, runID)
	}
	chats := spansWithPrefix(exporter, "chat ")
	if len(chats) == 0 {
		t.Fatal("no chat span exported, want the home turn's model call recorded as a chat span")
	}
	chat := chats[0]
	if got := otelSpanAttribute(t, chat, "gen_ai.usage.input_tokens").AsInt64(); got != inputTokens+cachedTokens {
		t.Fatalf("chat span gen_ai.usage.input_tokens = %d, want %d from the script's prompt and cached tokens", got, inputTokens+cachedTokens)
	}
	if got := otelSpanAttribute(t, chat, "gen_ai.usage.output_tokens").AsInt64(); got != completionTokens {
		t.Fatalf("chat span gen_ai.usage.output_tokens = %d, want %d from the script's completion tokens", got, completionTokens)
	}
	if got := otelSpanAttribute(t, chat, "gen_ai.usage.cache_read.input_tokens").AsInt64(); got != cachedTokens {
		t.Fatalf("chat span gen_ai.usage.cache_read.input_tokens = %d, want %d from the script's cached tokens", got, cachedTokens)
	}
	toolSpans := spansWithPrefix(exporter, "execute_tool "+readTool)
	if len(toolSpans) != 1 {
		t.Fatalf("execute_tool %s span count = %d, want exactly one from the home session's bridge tool call", readTool, len(toolSpans))
	}
	if got := otelSpanAttribute(t, toolSpans[0], "gen_ai.tool.name").AsString(); got != readTool {
		t.Fatalf("tool span gen_ai.tool.name = %q, want %q", got, readTool)
	}
}

func TestOtelCoreCloseFlushesSpansToOTLPEndpoint(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mu.Lock()
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	binDir := testkit.WriteAgyStub(t)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	workspace := testkit.GitRepo(t)
	fakeHost := testkit.NewACPHost()
	fakeHost.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	c, _ := newScratchCore(t, WithStarter(fakeHost.Starter()), WithModel("antigravity/next"))
	run, err := c.StartRun(context.Background(), Task{Text: "hello", Cwd: workspace})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Close(ctx); err != nil {
		t.Fatalf("Close() error = %v, want nil", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/v1/traces" {
		t.Fatalf("OTLP server received paths %v, want one export to /v1/traces from Close flushing the batch", paths)
	}
	if !bytes.Contains(bodies[0], []byte("invoke_agent "+TypeHome)) || !bytes.Contains(bodies[0], []byte(run.ID())) {
		t.Fatalf("OTLP export body does not contain the run span %q for run %q", "invoke_agent "+TypeHome, run.ID())
	}
}

func TestOtelDeclarativeWorkerEmitsStageModelAndToolSpans(t *testing.T) {
	const (
		inputTokens      = 1000
		outputTokens     = 200
		cacheReadTokens  = 400
		cacheWriteTokens = 300
	)
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("the scheduler is fixed"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTEL_TEST_API_KEY", "secret")
	usage := fmt.Sprintf(`"usage":{"prompt_tokens":%d,"completion_tokens":%d,"cache_write_tokens":%d,"prompt_tokens_details":{"cached_tokens":%d}}`, inputTokens, outputTokens, cacheWriteTokens, cacheReadTokens)
	readArgs, err := json.Marshal(map[string]string{"path": "note.txt"})
	if err != nil {
		t.Fatal(err)
	}
	submitArgs, err := json.Marshal(map[string]string{"markdown": "observed", "outcome": "advance"})
	if err != nil {
		t.Fatal(err)
	}
	readReply := fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"read-1","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}],%s}`, toolloop.ReadFileToolName, string(readArgs), usage)
	submitReply := fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"submit-1","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}],%s}`, toolloop.SubmitToolName, string(submitArgs), usage)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		if requests.Add(1) == 1 {
			_, _ = io.WriteString(w, readReply)
			return
		}
		_, _ = io.WriteString(w, submitReply)
	}))
	t.Cleanup(srv.Close)
	cfg := spec.ModelConfig{
		Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, APIKeyEnv: "OTEL_TEST_API_KEY", Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
		Roles:     map[spec.Role][]string{spec.Orchestrator: {"test/model"}},
	}
	manifestYAML := fmt.Sprintf(`document:
  dsl: 1.0.0
  name: otel-flow
do:
  - work:
      call: endmin:stage
      with:
        tools: [%s]
`, toolloop.ReadFileToolName)
	m, err := declspec.Parse([]byte(manifestYAML), workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := declspec.Validate(m, workspace); err != nil {
		t.Fatal(err)
	}
	tp, exporter := newOtelTestProvider(t)
	var finished []adapter.Finished
	drv, err := driver.New(m, adapter.Deps{
		Host:           otelWorkspaceHost{dir: workspace},
		AgentDir:       t.TempDir(),
		Models:         func() spec.ModelConfig { return cfg },
		TracerProvider: tp,
		Finish:         func(f adapter.Finished) { finished = append(finished, f) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := drv.Start(context.Background(), adapter.Brief{Task: "inspect the note"}); err != nil {
		t.Fatalf("Start() error = %v, want nil", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v, want one done workflow", finished)
	}
	stage := findOtelSpan(t, exporter, "endmin.stage work")
	if got := otelSpanAttribute(t, stage, "endmin.workflow").AsString(); got != "otel-flow" {
		t.Fatalf("declarative stage endmin.workflow = %q, want %q", got, "otel-flow")
	}
	if got := otelSpanAttribute(t, stage, "endmin.stage").AsString(); got != "work" {
		t.Fatalf("declarative stage endmin.stage = %q, want %q", got, "work")
	}
	if got := otelSpanAttribute(t, stage, "endmin.role").AsString(); got != spec.Orchestrator.String() {
		t.Fatalf("declarative stage endmin.role = %q, want %q", got, spec.Orchestrator.String())
	}
	workerStage := findOtelSpan(t, exporter, "endmin.stage "+string(spec.StageBrief))
	if got := otelSpanAttribute(t, workerStage, "endmin.stage").AsString(); got != string(spec.StageBrief) {
		t.Fatalf("worker stage endmin.stage = %q, want %q", got, string(spec.StageBrief))
	}
	chat := findOtelSpan(t, exporter, "chat model")
	if got := otelSpanAttribute(t, chat, "gen_ai.usage.input_tokens").AsInt64(); got != inputTokens {
		t.Fatalf("chat input tokens = %d, want %d", got, inputTokens)
	}
	if got := otelSpanAttribute(t, chat, "gen_ai.usage.output_tokens").AsInt64(); got != outputTokens {
		t.Fatalf("chat output tokens = %d, want %d", got, outputTokens)
	}
	if got := otelSpanAttribute(t, chat, "gen_ai.usage.cache_read.input_tokens").AsInt64(); got != cacheReadTokens {
		t.Fatalf("chat cache read tokens = %d, want %d", got, cacheReadTokens)
	}
	if got := otelSpanAttribute(t, chat, "gen_ai.usage.cache_creation.input_tokens").AsInt64(); got != cacheWriteTokens {
		t.Fatalf("chat cache creation tokens = %d, want %d", got, cacheWriteTokens)
	}
	tool := findOtelSpan(t, exporter, "execute_tool "+toolloop.ReadFileToolName)
	if got := otelSpanAttribute(t, tool, "gen_ai.tool.name").AsString(); got != toolloop.ReadFileToolName {
		t.Fatalf("tool span gen_ai.tool.name = %q, want %q", got, toolloop.ReadFileToolName)
	}
	if got := otelSpanAttribute(t, tool, "endmin.tool.status").AsString(); got != metrics.ToolOK {
		t.Fatalf("tool span endmin.tool.status = %q, want %q", got, metrics.ToolOK)
	}
}

func TestOtelUnconfiguredCoreIsNoop(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	c, _ := newScratchCore(t)
	if !otelmetrics.IsNoop(c.tracerProvider) {
		t.Fatalf("tracerProvider = %T, want a no-op provider without an OTLP endpoint", c.tracerProvider)
	}
	base := &testkit.MetricsRecorder{}
	if got := otelmetrics.WrapRecorder(base, c.tracerProvider); got != base {
		t.Fatalf("WrapRecorder(base) = %T, want base unchanged when tracing is unconfigured", got)
	}
	_, span := otelmetrics.StartRunSpan(context.Background(), c.tracerProvider, "run-1", TypeHome)
	if span.IsRecording() {
		t.Fatal("StartRunSpan returned a recording span, want no span when tracing is unconfigured")
	}
	span.End()
}
