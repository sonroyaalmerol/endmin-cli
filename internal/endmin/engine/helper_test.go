package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const forbiddenBinary = "p" + "i"

const (
	mockKey      = "mock-key"
	reviewDiff   = "diff --git a/retry.go b/retry.go\n--- a/retry.go\n+++ b/retry.go\n@@ -4 +4 @@\n-old\n+new\n"
	startPrompt  = "Refactor the scheduler to inject a clock and add deterministic tests."
	contractsDir = "../assets/workflows/endmin"
)

type selectCall struct {
	Title   string
	Options []string
}

type env struct {
	t        *testing.T
	ctx      context.Context
	agentDir string
	project  string
	store    workflow.Store
	fake     *portstest.Fake
	runner   *workertest.Runner
	engine   *engine.Engine

	endpoints availability.Endpoints

	mu              sync.Mutex
	zaiUsed         float64
	ollamaRemaining float64
	geminiRemaining float64
	failedReview    bool
	agyFailure      *worker.Result
	agyResponse     string
	llmURL          string
	llmMarkdown     string
	llmOutcome      string
	llmStatus       int
	llmScript       func(index int, request map[string]any) string
	llmRequests     []map[string]any
	selects         []selectCall
	events          []eventRecord
	onAgy           context.CancelFunc
}

func newEnv(t *testing.T) *env { t.Helper(); return newEnvWithModels(t, endmintest.TestPrefs()) }

func newBareEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWith(t, endmintest.TestPrefs(), false)
}

func newEnvWithModels(t *testing.T, models modelconfig.Config) *env {
	t.Helper()
	return newEnvWith(t, models, true)
}

func newEnvWith(t *testing.T, models modelconfig.Config, contracts bool) *env {
	t.Helper()
	agentDir := t.TempDir()
	if contracts {
		copyContracts(t, agentDir)
	}
	project := initRepo(t)
	e := &env{
		t:               t,
		ctx:             context.Background(),
		agentDir:        agentDir,
		project:         project,
		store:           workflow.New(agentDir),
		zaiUsed:         0,
		ollamaRemaining: 8,
		agyResponse:     "No actionable findings.",
	}
	e.startLLMServer()
	e.startQuotaServer()
	e.fake = portstest.New(agentDir, project)
	e.fake.SetCurrentModel(&ports.Current{Provider: "zai", ID: "glm-5.4"})
	e.fake.FindFn = func(provider, id string) (ports.ModelRef, bool) {
		return ports.ModelRef{Provider: provider, ID: id}, true
	}
	e.fake.AvailableFn = listModels(testPiInventory()...)
	e.fake.APIKeyFn = func(context.Context, string) (string, error) { return mockKey, nil }
	e.fake.SelectFn = func(_ context.Context, title string, options []string) (string, bool) {
		e.mu.Lock()
		e.selects = append(e.selects, selectCall{Title: title, Options: slices.Clone(options)})
		e.mu.Unlock()
		return options[0], true
	}
	e.runner = &workertest.Runner{}
	e.runner.Handler = e.route
	e.engine = engine.New(e.fake, e.runner, llm.DefaultDoer(), engine.Config{AgentDir: agentDir, Endpoints: e.endpoints, Models: e.withLLM(models), Events: e.captureEvent})
	return e
}

func testPiInventory() []ports.ModelRef {
	return []ports.ModelRef{
		{Provider: "zai", ID: "glm-5.3-flash"},
		{Provider: "ollama-cloud", ID: "mimo-v2.6-flash"},
		{Provider: "opencode-go", ID: "mimo-v2.6-flash"},
		{Provider: "zai", ID: "glm-5.4"},
		{Provider: "ollama-cloud", ID: "kimi-k2.7-code"},
		{Provider: "opencode-go", ID: "deepseek-v4.1-flash"},
	}
}

const agyModelsListing = "gemini-4-hydrogen-low\tGemini 4 Hydrogen Low\ngemini-4-carbon-medium\tGemini 4 Carbon Medium\n"

func copyContracts(t *testing.T, agentDir string) {
	t.Helper()
	target := filepath.Join(agentDir, "workflows", "workflow")
	for _, name := range []string{"stages", "workers"} {
		must(t, os.CopyFS(filepath.Join(target, name), os.DirFS(filepath.Join(contractsDir, name))))
	}
}

func (e *env) route(call workertest.Call) (worker.Result, error) {
	if call.Name == "git" && slices.Equal(call.Args, []string{"rev-parse", "--verify", "HEAD"}) {
		return worker.ExecRunner{}.Run(context.Background(), call.Name, call.Args, call.Opts, nil)
	}
	return e.exec(call)
}

func (e *env) exec(call workertest.Call) (worker.Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case call.Name == "agy" && call.Args[0] == "usage":
		return workertest.OK(fmt.Sprintf(`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":%v}]}]}}}`, e.geminiRemaining)), nil
	case call.Name == "agy" && call.Args[0] == "models":
		return workertest.OK(agyModelsListing), nil
	case call.Name == "agy":
		if e.onAgy != nil {
			e.onAgy()
		}
		if e.agyFailure != nil {
			return *e.agyFailure, nil
		}
		if e.failedReview {
			return worker.Result{Code: 3, Stderr: "429 quota"}, nil
		}
		return workertest.OK(`{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE","tool_name":"view_file","tool_info":{"parameters":{"AbsolutePath":"retry.go"}}}}` + "\n" + fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, e.agyHandoff(call.Args[len(call.Args)-1]))), nil
	case len(call.Args) > 0 && call.Args[0] == "rev-parse":
		return workertest.OK(e.project), nil
	case slices.Contains(call.Args, "diff"):
		return workertest.OK(reviewDiff), nil
	}
	return workertest.OK(""), nil
}

func (e *env) withLLM(models modelconfig.Config) modelconfig.Config {
	if models.Providers == nil {
		models.Providers = map[string]modelconfig.Provider{}
	}
	for _, provider := range []string{"zai", "ollama-cloud", "opencode-go", "anthropic", "custom"} {
		if _, ok := models.Providers[provider]; !ok {
			models.Providers[provider] = modelconfig.Provider{Tools: true}
		}
	}
	for name, provider := range models.Providers {
		if strings.TrimSpace(provider.BaseURL) == "" {
			provider.BaseURL = e.llmURL
			models.Providers[name] = provider
		}
		e.t.Setenv(modelconfig.APIKeyEnvName(name), mockKey)
	}
	return models
}

func (e *env) agyHandoff(prompt string) string {
	return endmintest.AgyHandoff(e.agyResponse, prompt)
}

func (e *env) startLLMServer() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			e.t.Errorf("read llm body: %v", err)
			return
		}
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			e.t.Errorf("decode llm body: %v", err)
		}
		e.mu.Lock()
		index := len(e.llmRequests)
		e.llmRequests = append(e.llmRequests, request)
		status := e.llmStatus
		script := e.llmScript
		markdown, outcome := e.llmMarkdown, e.llmOutcome
		e.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"message":"refused"}}`)
			return
		}
		reply := ""
		if script != nil {
			reply = script(index, request)
		}
		if reply == "" {
			stage := endmintest.LLMStage(request)
			if markdown == "" {
				markdown = endmintest.DefaultLLMMarkdown(stage)
			}
			if outcome == "" {
				outcome = endmintest.DefaultLLMOutcome(stage)
			}
			reply = endmintest.LLMSubmit(markdown, outcome)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	e.t.Cleanup(srv.Close)
	e.llmURL = srv.URL
}

type eventRecord struct {
	Kind string
	Data any
}

func (e *env) captureEvent(kind string, data any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, eventRecord{Kind: kind, Data: data})
}

func (e *env) eventKinds() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	kinds := make([]string, 0, len(e.events))
	for _, event := range e.events {
		kinds = append(kinds, event.Kind)
	}
	return kinds
}

func (e *env) set(fn func()) {
	e.mu.Lock()
	fn()
	e.mu.Unlock()
}

func (e *env) selectCalls() []selectCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.selects)
}

func (e *env) lastMessage() portstest.SentMessage {
	if len(e.fake.Messages) == 0 {
		return portstest.SentMessage{}
	}
	return e.fake.Messages[len(e.fake.Messages)-1]
}

func (e *env) messages() []portstest.SentMessage {
	return slices.Clone(e.fake.Messages)
}

func (e *env) lastNotify() portstest.NotifyCall {
	if len(e.fake.Notifies) == 0 {
		return portstest.NotifyCall{}
	}
	return e.fake.Notifies[len(e.fake.Notifies)-1]
}

func (e *env) activeTools() []string {
	return e.fake.Active()
}

func expectInput(t *testing.T, got, want engine.InputResult) {
	t.Helper()
	if got.Action != want.Action || got.Text != want.Text || (got.SendAfter == nil) != (want.SendAfter == nil) || (got.SendAfter != nil && *got.SendAfter != *want.SendAfter) {
		t.Fatalf("OnInput = %+v, want %+v", got, want)
	}
}

func (e *env) execute(tool, params string) (engine.ToolResult, error) {
	e.t.Helper()
	return e.engine.Execute(e.ctx, tool, "call-1", json.RawMessage(params), nil)
}

func (e *env) runID() string {
	e.t.Helper()
	runs, err := e.store.ReadDir(e.store.RunsDir())
	must(e.t, err)
	if len(runs) != 1 {
		e.t.Fatalf("expected exactly one run, got %d", len(runs))
	}
	return runs[0].Name()
}

func (e *env) runIDs() []string {
	e.t.Helper()
	runs, err := e.store.ReadDir(e.store.RunsDir())
	if os.IsNotExist(err) {
		return nil
	}
	must(e.t, err)
	var out []string
	for _, run := range runs {
		out = append(out, run.Name())
	}
	return out
}

func (e *env) readState(id string) workflow.State {
	e.t.Helper()
	st, err := e.store.ReadState(id)
	must(e.t, err)
	return st
}

func (e *env) marker() ports.Marker {
	e.t.Helper()
	marker, ok := workflow.StageMarker(e.fake)
	if !ok {
		e.t.Fatalf("no stage marker in session")
	}
	return marker
}

func (e *env) lastMarkerEntry() string {
	e.t.Helper()
	entries := e.fake.CustomEntries(workflow.MarkerType)
	if len(entries) == 0 {
		e.t.Fatalf("no %s entry in session", workflow.MarkerType)
	}
	return string(entries[len(entries)-1])
}

func (e *env) beginStage() {
	e.t.Helper()
	if last := e.lastMessage(); last.Text != "/workflow-begin --inherit" || !last.Opts.ExpandTemplates {
		e.t.Fatalf("expected the new session to receive /workflow-begin --inherit, got %+v", last)
	}
	e.engine.OnSessionStart(e.ctx)
	must(e.t, e.engine.RunCommand(e.ctx, "workflow-begin", "--inherit"))
}

func (e *env) startResearch(task string) string {
	e.t.Helper()
	res, err := e.execute("workflow_start", fmt.Sprintf(`{"task":%q}`, task))
	must(e.t, err)
	if res.Text != "Opening a fresh Research session when this turn settles." || !res.Terminate {
		e.t.Fatalf("workflow_start = %+v", res)
	}
	e.settle()
	must(e.t, e.engine.RunCommand(e.ctx, "workflow", ""))
	id := e.runID()
	e.beginStage()
	return id
}

func (e *env) settle() {
	e.t.Helper()
	e.engine.OnAgentSettled(e.ctx, engine.SettledEvent{})
}

func (e *env) settleAborted() {
	e.t.Helper()
	e.engine.OnAgentSettled(e.ctx, engine.SettledEvent{Aborted: true})
}

func (e *env) repairMessage() string {
	e.t.Helper()
	marker := e.marker()
	schema, ok := pipeline.Lookup(pipeline.StageID(workflow.Stages[marker.Stage].Name))
	if !ok {
		e.t.Fatalf("no pipeline schema for stage %d", marker.Stage)
	}
	return fmt.Sprintf(
		workflow.HandoffRepairFmt,
		workflow.Stages[marker.Stage].Label,
		e.store.ArtifactPath(marker.ID, marker.Stage),
		strings.Join(schema.Headings, ", "),
		strings.Join(schema.OutcomeEnum(), ", "),
	)
}

func (e *env) expectMessage(text string, expand bool) {
	e.t.Helper()
	last := e.lastMessage()
	if last.Text != text || last.Opts.ExpandTemplates != expand {
		e.t.Fatalf("last message = %+v, want %q (expand %v)", last, text, expand)
	}
}

func (e *env) expectStatus(text string) {
	e.t.Helper()
	if len(e.fake.Statuses) == 0 {
		e.t.Fatalf("no status set, want %q", text)
	}
	if got := e.fake.Statuses[len(e.fake.Statuses)-1]; got != (portstest.StatusCall{Key: "workflow", Text: text}) {
		e.t.Fatalf("last status = %+v, want %q", got, text)
	}
}

func (e *env) expectNotify(level, text string) {
	e.t.Helper()
	want := portstest.NotifyCall{Level: level, Message: text}
	if got := e.lastNotify(); got != want {
		e.t.Fatalf("last notify = %+v, want %+v", got, want)
	}
}

func (e *env) handoff(markdown, outcome string) engine.ToolResult {
	e.t.Helper()
	doc := handoffMarkdown(e.t, e.marker().Stage, markdown)
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":%q}`, doc, outcome))
	must(e.t, err)
	return res
}

func handoffMarkdown(t *testing.T, stage int, body string) string {
	t.Helper()
	schema, ok := pipeline.Lookup(pipeline.StageID(workflow.Stages[stage].Name))
	if !ok {
		t.Fatalf("no pipeline schema for stage %d", stage)
	}
	parts := make([]string, 0, len(schema.Headings))
	for _, heading := range schema.Headings {
		parts = append(parts, "## "+heading+"\n"+body)
	}
	return strings.Join(parts, "\n\n")
}

func (e *env) receipt(id, stage, artifact string) {
	e.t.Helper()
	e.fake.AppendEntry(workflow.WorkerReceiptType, map[string]any{"runId": id, "stage": stage, "artifact": artifact, "model": "glm"})
}

func (e *env) advanceWithReceipt(outcome string) {
	e.t.Helper()
	id := e.marker().ID
	stage := e.marker().Stage
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	e.receipt(id, "implement", e.store.ArtifactPath(id, 3))
	res := e.handoff("# Handoff "+workflow.Stages[stage].Name, outcome)
	want := fmt.Sprintf("Handoff saved: %s. Stop now; endmin-cli applies outcome %q automatically when this turn settles.", e.store.ArtifactPath(id, stage), outcome)
	if res.Text != want || !res.Terminate {
		e.t.Fatalf("handoff = %+v, want %q", res, want)
	}
}

func (e *env) nextAuto() {
	e.t.Helper()
	e.settle()
	e.expectMessage("/workflow-next --auto", true)
	must(e.t, e.engine.RunCommand(e.ctx, "workflow-next", "--auto"))
}

func (e *env) advanceTo(stage int) {
	e.t.Helper()
	for e.marker().Stage < stage {
		e.advanceWithReceipt("advance")
		e.nextAuto()
		e.beginStage()
	}
}

func (e *env) expectActive(want ...string) {
	e.t.Helper()
	if got := e.activeTools(); !slices.Equal(got, want) {
		e.t.Fatalf("active tools = %q, want %q", got, want)
	}
}

var must = endmintest.Must

func expectError(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q, got nil", text)
	}
	if err.Error() != text {
		t.Fatalf("error = %q, want %q", err.Error(), text)
	}
}

func initRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	endmintest.Git(t, repo, "init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "retry.go"), []byte("package retry\n"), 0o600))
	endmintest.Git(t, repo, "add", "-A")
	endmintest.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init")
	return repo
}

func (e *env) readFile(path string) string {
	e.t.Helper()
	data, err := e.store.ReadFile(path)
	must(e.t, err)
	return string(data)
}

func listModels(refs ...ports.ModelRef) func(context.Context) ([]ports.Model, error) {
	models := make([]ports.Model, 0, len(refs))
	for _, ref := range refs {
		models = append(models, ports.Model{Provider: ref.Provider, ID: ref.ID})
	}
	return func(context.Context) ([]ports.Model, error) { return models, nil }
}

func (e *env) startQuotaServer() {
	e.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/glm":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"limits": []any{map[string]any{"percentage": e.zaiUsed}}},
			})
		case "/mimo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"included":  map[string]any{"session": map[string]any{"remaining_percent": e.ollamaRemaining}},
				"purchased": map[string]any{"balance_usd": 20},
			})
		case "/go":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"usage": map[string]any{
					"rolling": map[string]any{"status": "ok", "percent": 0},
					"weekly":  map[string]any{"status": "ok", "percent": 0},
					"monthly": map[string]any{"status": "ok", "percent": 0},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	e.t.Cleanup(srv.Close)
	e.endpoints = availability.Endpoints{GLM: srv.URL + "/glm", Mimo: srv.URL + "/mimo", Go: srv.URL + "/go"}
}
