package coding_test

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

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const forbiddenBinary = "p" + "i"

const (
	mockKey     = "mock-key"
	reviewDiff  = "diff --git a/retry.go b/retry.go\n--- a/retry.go\n+++ b/retry.go\n@@ -4 +4 @@\n-old\n+new\n"
	startPrompt = "Refactor the scheduler to inject a clock and add deterministic tests."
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
	fake     *testkit.FakePorts
	runner   *Runner
	engine   *coding.Engine
	memory   *memory.Store

	mu           sync.Mutex
	failedReview bool
	agyFailure   *adapter.Result
	agyResponse  string
	llmURL       string
	llmMarkdown  string
	llmOutcome   string
	llmStatus    int
	llmScript    func(index int, request map[string]any) string
	finished     []adapter.Finished
	llmRequests  []map[string]any
	selects      []selectCall
	events       []eventRecord
	onAgy        context.CancelFunc
}

func newEnv(t *testing.T) *env { t.Helper(); return newEnvWithModels(t, testkit.TestPrefs()) }

func newBareEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWith(t, testkit.TestPrefs(), false)
}

func newEnvWithModels(t *testing.T, models spec.ModelConfig) *env {
	t.Helper()
	return newEnvWith(t, models, true)
}

func newEnvWith(t *testing.T, models spec.ModelConfig, contracts bool) *env {
	t.Helper()
	t.Setenv("PATH", testkit.WriteAgyStub(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
	agentDir := t.TempDir()
	if contracts {
		copyContracts(t, agentDir)
	}
	project := initRepo(t)
	e := &env{
		t:           t,
		ctx:         context.Background(),
		agentDir:    agentDir,
		project:     project,
		store:       openTestStore(t, agentDir),
		agyResponse: "No actionable findings.",
	}
	e.startLLMServer()
	e.fake = testkit.NewFakePorts(agentDir, project)
	e.fake.SetCurrentModel(&spec.Current{Provider: "zai", ID: "glm-5.4"})
	e.fake.FindFn = func(provider, id string) (spec.ModelRef, bool) {
		return spec.ModelRef{Provider: provider, ID: id}, true
	}
	e.fake.AvailableFn = listModels(testPiInventory()...)
	e.fake.APIKeyFn = func(context.Context, string) (string, error) { return mockKey, nil }
	e.fake.SelectFn = func(_ context.Context, title string, options []string) (string, bool) {
		e.mu.Lock()
		e.selects = append(e.selects, selectCall{Title: title, Options: slices.Clone(options)})
		e.mu.Unlock()
		return options[0], true
	}
	e.runner = &Runner{}
	e.runner.Handler = e.route
	mem, err := memory.Open(t.Context(), agentDir, memory.RepoIdentity{ID: "testrepo01", CanonicalRoot: project})
	must(t, err)
	t.Cleanup(func() {
		if err := mem.Close(); err != nil {
			t.Error(err)
		}
	})
	e.memory = mem
	e.engine = newTestEngine(t, e.fake, e.runner, llm.DefaultDoer(), coding.Config{AgentDir: agentDir, AgentLoop: agentLoop(e.runner), Models: e.withLLM(models).Now, Memory: mem, Events: e.captureEvent, Finish: func(f adapter.Finished) {
		e.mu.Lock()
		e.finished = append(e.finished, f)
		e.mu.Unlock()
	}})
	return e
}

func openTestStore(t *testing.T, agentDir string) workflow.Store {
	t.Helper()
	store := workflow.New(agentDir, coding.Contracts())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func newTestEngine(t *testing.T, host spec.Host, runner adapter.Runner, doer llm.Doer, cfg coding.Config) *coding.Engine {
	t.Helper()
	engine := coding.New(host, runner, doer, cfg)
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Error(err)
		}
	})
	return engine
}

func testPiInventory() []spec.ModelRef {
	return []spec.ModelRef{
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
	must(t, os.CopyFS(target, coding.Contracts()))
}

func (e *env) route(call Call) (adapter.Result, error) {
	if call.Name == "git" && slices.Equal(call.Args, []string{"rev-parse", "--verify", "HEAD"}) {
		return execrun.Runner{}.Run(context.Background(), call.Name, call.Args, call.Opts, nil)
	}
	return e.exec(call)
}

func (e *env) exec(call Call) (adapter.Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case call.Name == "agy" && slices.Contains(call.Args, "models"):
		return OK(agyModelsListing), nil
	case call.Name == "agy":
		if e.onAgy != nil {
			e.onAgy()
		}
		if e.agyFailure != nil {
			return *e.agyFailure, nil
		}
		if e.failedReview {
			return adapter.Result{Code: 3, Stderr: "429 quota"}, nil
		}
		return OK(`{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE","tool_name":"view_file","tool_info":{"parameters":{"AbsolutePath":"retry.go"}}}}` + "\n" + fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, e.agyHandoff(call.Args[len(call.Args)-1]))), nil
	case len(call.Args) > 0 && call.Args[0] == "rev-parse":
		return OK(e.project), nil
	case slices.Contains(call.Args, "diff"):
		return OK(reviewDiff), nil
	}
	return OK(""), nil
}

func (e *env) withLLM(models spec.ModelConfig) spec.ModelConfig {
	if models.Providers == nil {
		models.Providers = map[string]spec.Provider{}
	}
	for _, provider := range []string{"zai", "ollama-cloud", "opencode-go", "anthropic", "custom"} {
		if _, ok := models.Providers[provider]; !ok {
			models.Providers[provider] = spec.Provider{Tools: spec.BoolPtr(true)}
		}
	}
	for name, provider := range models.Providers {
		if strings.TrimSpace(provider.BaseURL) == "" {
			provider.BaseURL = e.llmURL
			models.Providers[name] = provider
		}
		e.t.Setenv(spec.APIKeyEnvName(name), mockKey)
	}
	return models
}

func (e *env) agyHandoff(prompt string) string {
	return testkit.AgyHandoff(e.agyResponse, prompt)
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
			stage := testkit.LLMStage(request)
			if markdown == "" {
				markdown = testkit.DefaultLLMMarkdown(stage)
			}
			if outcome == "" {
				outcome = testkit.DefaultLLMOutcome(stage)
			}
			reply = testkit.LLMSubmitValue(markdown, outcome, testkit.DefaultLLMValue(stage))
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

func (e *env) lastMessage() testkit.SentMessage {
	if len(e.fake.Messages) == 0 {
		return testkit.SentMessage{}
	}
	return e.fake.Messages[len(e.fake.Messages)-1]
}

func (e *env) messages() []testkit.SentMessage {
	return slices.Clone(e.fake.Messages)
}

func (e *env) lastNotify() testkit.NotifyCall {
	if len(e.fake.Notifies) == 0 {
		return testkit.NotifyCall{}
	}
	return e.fake.Notifies[len(e.fake.Notifies)-1]
}

func (e *env) activeTools() []string {
	return e.fake.Active()
}

func expectInput(t *testing.T, got, want adapter.InputResult) {
	t.Helper()
	if got.Action != want.Action || got.Text != want.Text || (got.SendAfter == nil) != (want.SendAfter == nil) || (got.SendAfter != nil && *got.SendAfter != *want.SendAfter) {
		t.Fatalf("OnInput = %+v, want %+v", got, want)
	}
}

func (e *env) execute(tool, params string) (adapter.ToolResult, error) {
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

func (e *env) marker() spec.Marker {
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
	must(e.t, e.engine.Start(e.ctx, adapter.Brief{Task: task}))
	id := e.runID()
	e.beginStage()
	return id
}

func (e *env) settle() {
	e.t.Helper()
	e.engine.OnAgentSettled(e.ctx, adapter.SettledEvent{})
}

// say is the operator writing to the session, and the turn it starts settling.
func (e *env) say(text string) {
	e.t.Helper()
	e.engine.OnInput(e.ctx, adapter.InputEvent{Text: text, Source: coding.SourceInteractive})
	e.settle()
}

func (e *env) settleAborted() {
	e.t.Helper()
	e.engine.OnAgentSettled(e.ctx, adapter.SettledEvent{Aborted: true})
}

func (e *env) repairMessage() string {
	e.t.Helper()
	marker := e.marker()
	schema, ok := spec.LookupSchema(spec.StageID(workflow.Stages[marker.Stage].Name))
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
	if got := e.fake.Statuses[len(e.fake.Statuses)-1]; got != (testkit.StatusCall{Key: "workflow", Text: text}) {
		e.t.Fatalf("last status = %+v, want %q", got, text)
	}
}

func (e *env) expectNotify(level, text string) {
	e.t.Helper()
	want := testkit.NotifyCall{Level: level, Message: text}
	if got := e.lastNotify(); got != want {
		e.t.Fatalf("last notify = %+v, want %+v", got, want)
	}
}

func (e *env) handoff(markdown, outcome string) adapter.ToolResult {
	e.t.Helper()
	doc := handoffMarkdown(e.t, e.marker().Stage, markdown)
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":%q}`, doc, outcome))
	must(e.t, err)
	return res
}

// handoffWithCommits saves a done Execute handoff that lists commits.
func (e *env) handoffWithCommits(markdown, commits string) adapter.ToolResult {
	e.t.Helper()
	doc := handoffMarkdown(e.t, e.marker().Stage, markdown) + "\n\n## Commits\n" + commits
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, doc))
	must(e.t, err)
	return res
}

func handoffMarkdown(t *testing.T, stage int, body string) string {
	t.Helper()
	schema, ok := spec.LookupSchema(spec.StageID(workflow.Stages[stage].Name))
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
	want := fmt.Sprintf("Handoff saved: %s. Stop now; endmin applies outcome %q automatically when this turn settles.", e.store.ArtifactPath(id, stage), outcome)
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

var must = testkit.Must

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
	testkit.Git(t, repo, "init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "retry.go"), []byte("package retry\n"), 0o600))
	testkit.Git(t, repo, "add", "-A")
	testkit.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init")
	return repo
}

func (e *env) readFile(path string) string {
	e.t.Helper()
	data, err := e.store.ReadFile(path)
	must(e.t, err)
	return string(data)
}

func listModels(refs ...spec.ModelRef) func(context.Context) ([]spec.Model, error) {
	models := make([]spec.Model, 0, len(refs))
	for _, ref := range refs {
		models = append(models, spec.Model{Provider: ref.Provider, ID: ref.ID})
	}
	return func(context.Context) ([]spec.Model, error) { return models, nil }
}

const workerForbiddenBinary = "p" + "i"

const (
	runID            = "run-abc123"
	workerReviewDiff = "diff --git a/retry.go b/retry.go\n--- a/retry.go\n+++ b/retry.go\n@@ -4 +4 @@\n-old\n+new\n"
	reviewHunk       = "-old\n+new\n"
	reviewTask       = "Review retry change"
	deadlineErr      = `AGY_ERROR: {"short_error":"print timeout after 1m30s while the agent was waiting on 1 background task(s)","status":"DEADLINE_EXCEEDED","reason":"print_timeout"}`
)

type workerEnv struct {
	t        *testing.T
	agentDir string
	repo     string
	llmURL   string
	fake     *testkit.FakePorts
	runner   *Runner
	discover *coding.DiscoverWorker
	impl     *coding.ImplementWorker
	monitor  *worker.Monitor

	mu           sync.Mutex
	failedReview bool
	agyFailure   *adapter.Result
	agyResponse  string
	llmMarkdown  string
	llmOutcome   string
	llmValue     string
	llmStatus    int
	llmScript    func(index int, request map[string]any) string
	llmRequests  []map[string]any
	llmModel     string
	llmPrompt    string
	prompts      [][]string
	onAgy        context.CancelFunc
	agyListing   string
}

func workerTestPiInventory() []string {
	return []string{
		"zai/glm-5.3-flash",
		"ollama-cloud/mimo-v2.6-flash",
		"opencode-go/mimo-v2.6-flash",
		"zai/glm-5.4",
		"ollama-cloud/kimi-k2.7-code",
		"opencode-go/deepseek-v4.1-flash",
	}
}

func workerListModels(keys ...string) func(context.Context) ([]spec.Model, error) {
	models := make([]spec.Model, 0, len(keys))
	for _, key := range keys {
		provider, id, _ := strings.Cut(key, "/")
		models = append(models, spec.Model{Provider: provider, ID: id})
	}
	return func(context.Context) ([]spec.Model, error) { return models, nil }
}

const defaultAgyListing = "gemini-4-hydrogen-low\tGemini 4 Hydrogen Low\ngemini-4-carbon-medium\tGemini 4 Carbon Medium\n"

func workerNewEnv(t *testing.T) *workerEnv {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := testkit.WriteAgyStub(t)
	if existing := os.Getenv("PATH"); existing != "" {
		path += string(os.PathListSeparator) + existing
	}
	t.Setenv("PATH", path)
	agentDir := t.TempDir()
	t.Setenv("ENDMIN_DIR", agentDir)
	repo := t.TempDir()
	reviewRepo(t, repo)
	e := &workerEnv{
		t:           t,
		agentDir:    agentDir,
		repo:        repo,
		agyListing:  defaultAgyListing,
		agyResponse: "No actionable findings.",
	}
	e.startLLMServer()
	e.fake = testkit.NewFakePorts(agentDir, repo)
	e.fake.FindFn = func(provider, id string) (spec.ModelRef, bool) {
		return spec.ModelRef{Provider: provider, ID: id}, true
	}
	e.fake.APIKeyFn = func(context.Context, string) (string, error) {
		return "mock-key", nil
	}
	e.fake.AvailableFn = workerListModels(workerTestPiInventory()...)
	e.runner = &Runner{}
	e.runner.Handler = e.exec
	e.monitor = worker.NewMonitor(e.fake, e.agentDir)
	shared := e.deps(testkit.TestPrefs())
	e.discover = coding.NewDiscoverWorker(shared)
	e.impl = coding.NewImplementWorker(shared)
	e.fake.SelectFn = func(_ context.Context, _ string, options []string) (string, bool) {
		e.mu.Lock()
		e.prompts = append(e.prompts, options)
		e.mu.Unlock()
		return options[0], true
	}
	return e
}

func (e *workerEnv) deps(models spec.ModelConfig) coding.Deps {
	e.t.Helper()
	catalog := spec.NewAgyCatalog(coding.CommandRunner(e.runner))
	_, _ = catalog.Models(context.Background())
	e.runner.Reset()
	if models.Providers == nil {
		models.Providers = map[string]spec.Provider{}
	}
	for _, provider := range []string{"zai", "ollama-cloud", "opencode-go", "anthropic", "custom"} {
		if _, ok := models.Providers[provider]; !ok {
			models.Providers[provider] = spec.Provider{Tools: spec.BoolPtr(true)}
		}
	}
	for name, provider := range models.Providers {
		if strings.TrimSpace(provider.BaseURL) == "" {
			provider.BaseURL = e.llmURL
			models.Providers[name] = provider
		}
		e.t.Setenv(spec.APIKeyEnvName(name), "test-key")
	}
	return coding.Deps{
		Host:    e.fake,
		Runner:  e.runner,
		Agy:     catalog,
		Doer:    llm.DefaultDoer(),
		Store:   openTestStore(e.t, e.agentDir),
		Monitor: e.monitor,
		Config:  coding.WorkerConfig{Models: models.Now, AgentLoop: agentLoop(e.runner)},
	}
}

func (e *workerEnv) agyHandoff(prompt string) string {
	return testkit.AgyHandoff(e.agyResponse, prompt)
}

func (e *workerEnv) startLLMServer() {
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
		if model, ok := request["model"].(string); ok {
			e.llmModel = model
		}
		if messages, ok := request["messages"].([]any); ok {
			for _, message := range slices.Backward(messages) {
				message, _ := message.(map[string]any)
				if message["role"] == "user" {
					if content, ok := message["content"].(string); ok {
						e.llmPrompt = content
						break
					}
				}
			}
		}
		status := e.llmStatus
		script := e.llmScript
		markdown, outcome, value := e.llmMarkdown, e.llmOutcome, e.llmValue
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
			stage := testkit.LLMStage(request)
			if markdown == "" {
				markdown = testkit.DefaultLLMMarkdown(stage)
			}
			if outcome == "" {
				outcome = testkit.DefaultLLMOutcome(stage)
			}
			if value == "" {
				value = testkit.DefaultLLMValue(stage)
			}
			reply = testkit.LLMSubmitValue(markdown, outcome, value)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	e.t.Cleanup(srv.Close)
	e.llmURL = srv.URL
}

func (e *workerEnv) llmModels() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.llmRequests))
	for _, request := range e.llmRequests {
		model, _ := request["model"].(string)
		out = append(out, model)
	}
	return out
}

func (e *workerEnv) lastLLMPrompt() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.llmPrompt
}

func (e *workerEnv) resetLLM() {
	e.mu.Lock()
	e.llmRequests = nil
	e.llmModel = ""
	e.llmPrompt = ""
	e.mu.Unlock()
}

func (e *workerEnv) exec(call Call) (adapter.Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case call.Name == "agy" && slices.Contains(call.Args, "models"):
		return OK(e.agyListing), nil
	case call.Name == "agy":
		if e.onAgy != nil {
			e.onAgy()
		}
		if e.agyFailure != nil {
			return *e.agyFailure, nil
		}
		if e.failedReview {
			return adapter.Result{Code: 3, Stderr: "429 quota"}, nil
		}
		return OK(`{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE","tool_name":"view_file","tool_info":{"parameters":{"AbsolutePath":"retry.go"}}}}` + "\n" + fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, e.agyHandoff(call.Args[len(call.Args)-1]))), nil
	case len(call.Args) > 0 && call.Args[0] == "rev-parse":
		return OK(e.repo), nil
	case slices.Contains(call.Args, "diff"):
		return OK(workerReviewDiff), nil
	}
	return OK(""), nil
}

func (e *workerEnv) set(fn func()) {
	e.mu.Lock()
	fn()
	e.mu.Unlock()
}

func (e *workerEnv) promptLabels() [][]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.prompts)
}

func (e *workerEnv) resetPrompts() {
	e.mu.Lock()
	e.prompts = nil
	e.mu.Unlock()
}

func (e *workerEnv) stagedRun(state bool) string {
	t := e.t
	store := openTestStore(t, e.agentDir)
	run := store.RunDir(runID)
	workerMust(t, store.WriteFile(filepath.Join(run, "cwd.txt"), []byte(e.repo), 0o600))
	if state {
		workerMust(t, store.WriteFile(filepath.Join(run, "state.json"), []byte("{}"), 0o600))
	}
	workerMust(t, store.WriteFile(filepath.Join(run, "04_execute", "output", "execution.md"), []byte("Test scope: retry.go"), 0o600))
	workerMust(t, store.WriteFile(filepath.Join(store.Workspace(), "workers", "review.md"), []byte("REVIEW CONTRACT: review only."), 0o600))
	workerMust(t, store.WriteFile(filepath.Join(store.Workspace(), "workers", "discover.md"), []byte("DISCOVER CONTRACT."), 0o600))
	return run
}

func reviewParams(paths ...string) coding.DiscoverParams {
	return coding.DiscoverParams{Prompt: reviewTask, Stage: "review", RunID: runID, ReviewPaths: paths}
}

func standaloneParams() coding.DiscoverParams {
	return coding.DiscoverParams{Prompt: "Audit the retry logic", Model: "gemini-4-hydrogen-low"}
}

var workerMust = testkit.Must

func expectResultError(t *testing.T, res adapter.ToolResult, err error, contains string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error containing %q, got result %+v", contains, res)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("error = %q, want it to contain %q", err.Error(), contains)
	}
}

func workerInitRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	testkit.Git(t, repo, "init", "-q")
	testkit.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init")
	return repo
}

func write(t *testing.T, path, content string) {
	t.Helper()
	workerMust(t, os.MkdirAll(filepath.Dir(path), 0o700))
	workerMust(t, os.WriteFile(path, []byte(content), 0o600))
}

func writeRun(t *testing.T, store workflow.Store, path, content string) {
	t.Helper()
	if store.FS != nil && store.FS.Contains(path) {
		workerMust(t, store.WriteFile(path, []byte(content), 0o600))
		return
	}
	write(t, path, content)
}

func commitAll(t *testing.T, repo string) {
	t.Helper()
	testkit.Git(t, repo, "add", "-A")
	testkit.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "snapshot")
}

type Call struct {
	Name string
	Args []string
	Opts adapter.RunOpts
}

type Runner struct {
	mu      sync.Mutex
	calls   []Call
	Handler func(call Call) (adapter.Result, error)
}

func OK(stdout string) adapter.Result {
	return adapter.Result{Stdout: stdout}
}

func (r *Runner) Run(_ context.Context, name string, args []string, opts adapter.RunOpts, onLine func(string)) (adapter.Result, error) {
	call := Call{Name: name, Args: slices.Clone(args), Opts: opts}
	r.mu.Lock()
	r.calls = append(r.calls, call)
	handler := r.Handler
	r.mu.Unlock()
	if handler == nil {
		return adapter.Result{}, nil
	}
	result, err := handler(call)
	if err != nil {
		return result, err
	}
	if onLine != nil {
		for line := range strings.SplitSeq(result.Stdout, "\n") {
			if line != "" {
				onLine(line)
			}
		}
	}
	return result, nil
}

func (r *Runner) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *Runner) Names() []string {
	calls := r.Calls()
	names := make([]string, 0, len(calls))
	for _, call := range calls {
		names = append(names, call.Name)
	}
	return names
}

func (r *Runner) Last() (Call, bool) {
	calls := r.Calls()
	if len(calls) == 0 {
		return Call{}, false
	}
	return calls[len(calls)-1], true
}

func (r *Runner) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
}

// quietFeed is a feed nobody watches.
func quietFeed(key string) *worker.Feed {
	return worker.NewMonitor(nil, "").Start(spec.Implementer, key, nil)
}

// reviewRepo makes dir a repository whose retry.go has one changed line, the
// change a scoped review reads.
func reviewRepo(t *testing.T, dir string) {
	t.Helper()
	testkit.RequireGit(t)
	testkit.Git(t, dir, "init", "-q")
	must(t, os.WriteFile(filepath.Join(dir, "retry.go"), []byte("package retry\n\n// retry\nold\n"), 0o600))
	testkit.Git(t, dir, "add", "retry.go")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "first")
	must(t, os.WriteFile(filepath.Join(dir, "retry.go"), []byte("package retry\n\n// retry\nnew\n"), 0o600))
}

func inspectPatch(request map[string]any) string {
	if testkit.LLMStage(request) != "review" || !strings.Contains(fmt.Sprint(request["tools"]), "review_diff") {
		return ""
	}
	messages, _ := request["messages"].([]any)
	for _, item := range messages {
		message, _ := item.(map[string]any)
		if message["role"] == "tool" {
			return ""
		}
	}
	return testkit.LLMToolCall("inspect", "review_diff", `{"offset":1}`)
}
