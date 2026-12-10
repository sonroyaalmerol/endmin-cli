package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/availability"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/engine"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/pipeline"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports/portstest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker/workertest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

const (
	mockKey      = "mock-key"
	reviewDiff   = "diff --git a/retry.go b/retry.go\n--- a/retry.go\n+++ b/retry.go\n@@ -4 +4 @@\n-old\n+new\n"
	startPrompt  = "Refactor the scheduler to inject a clock and add deterministic tests."
	contractsDir = "../assets/workflows/mwp"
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
	piResponse      string
	selects         []selectCall
	onAgy           context.CancelFunc
}

func newEnv(t *testing.T) *env { t.Helper(); return newEnvWithModels(t, testPrefs()) }

func newEnvWithModels(t *testing.T, models modelconfig.Config) *env {
	t.Helper()
	agentDir := t.TempDir()
	copyContracts(t, agentDir)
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
		piResponse:      `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"See retry.go:4 and retry.go:40."}]}}`,
	}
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
	e.engine = engine.New(e.fake, e.runner, availability.DefaultDoer(), engine.Config{AgentDir: agentDir, Endpoints: e.endpoints, Models: models})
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

func testPrefs() modelconfig.Config {
	return modelconfig.Config{
		Scouts:       []string{"zai/glm-5.3-flash", "ollama-cloud/mimo-v2.6-flash", "opencode-go/mimo-v2.6-flash"},
		Implementers: []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash"},
		Antigravity:  []string{"gemini-4-hydrogen-low", "gemini-4-carbon-medium"},
		Reviewer:     []string{"zai/glm-5.4"},
		Compaction:   []string{"zai/glm-5.3-flash", "zai/glm-5.4"},
		Preferences:  []string{"zai/glm-5.3-flash", "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "opencode-go/mimo-v2.6-flash"},
	}
}

func copyContracts(t *testing.T, agentDir string) {
	t.Helper()
	target := filepath.Join(agentDir, "workflows", "mwp")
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
		return workertest.OK(`{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE","tool_name":"view_file","tool_info":{"parameters":{"AbsolutePath":"retry.go"}}}}` + "\n" + fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, e.agyResponse)), nil
	case call.Name == "pi":
		return workertest.OK(e.piResponse), nil
	case len(call.Args) > 0 && call.Args[0] == "rev-parse":
		return workertest.OK(e.project), nil
	case slices.Contains(call.Args, "diff"):
		return workertest.OK(reviewDiff), nil
	}
	return workertest.OK(""), nil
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

func (e *env) execute(tool, params string) (engine.ToolResult, error) {
	e.t.Helper()
	return e.engine.Execute(e.ctx, tool, "call-1", json.RawMessage(params), nil)
}

func (e *env) runID() string {
	e.t.Helper()
	runs, err := os.ReadDir(e.store.RunsDir())
	must(e.t, err)
	if len(runs) != 1 {
		e.t.Fatalf("expected exactly one run, got %d", len(runs))
	}
	return runs[0].Name()
}

func (e *env) runIDs() []string {
	e.t.Helper()
	runs, err := os.ReadDir(e.store.RunsDir())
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
	if last := e.lastMessage(); last.Text != "/mwp-begin --inherit" || !last.Opts.ExpandTemplates {
		e.t.Fatalf("expected the new session to receive /mwp-begin --inherit, got %+v", last)
	}
	e.engine.OnSessionStart(e.ctx)
	must(e.t, e.engine.RunCommand(e.ctx, "mwp-begin", "--inherit"))
}

func (e *env) startResearch(task string) string {
	e.t.Helper()
	res, err := e.execute("mwp_start", fmt.Sprintf(`{"task":%q}`, task))
	must(e.t, err)
	if res.Text != "Opening a fresh Research session when this turn settles." || !res.Terminate {
		e.t.Fatalf("mwp_start = %+v", res)
	}
	e.settle()
	must(e.t, e.engine.RunCommand(e.ctx, "mwp", ""))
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
	if got := e.fake.Statuses[len(e.fake.Statuses)-1]; got != (portstest.StatusCall{Key: "mwp", Text: text}) {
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
	res, err := e.execute("mwp_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":%q}`, doc, outcome))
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
	want := fmt.Sprintf("Handoff saved: %s. Stop now; Pi applies outcome %q automatically when this turn settles.", e.store.ArtifactPath(id, stage), outcome)
	if res.Text != want || !res.Terminate {
		e.t.Fatalf("handoff = %+v, want %q", res, want)
	}
}

func (e *env) nextAuto() {
	e.t.Helper()
	e.settle()
	e.expectMessage("/mwp-next --auto", true)
	must(e.t, e.engine.RunCommand(e.ctx, "mwp-next", "--auto"))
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

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func expectError(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q, got nil", text)
	}
	if err.Error() != text {
		t.Fatalf("error = %q, want %q", err.Error(), text)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func initRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "retry.go"), []byte("package retry\n"), 0o600))
	git(t, repo, "add", "-A")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init")
	return repo
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return string(data)
}

func labels(options []string) []string {
	out := make([]string, 0, len(options))
	for _, option := range options {
		out = append(out, strings.SplitN(option, " — ", 2)[0])
	}
	return out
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
