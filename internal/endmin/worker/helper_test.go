package worker_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/router"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const forbiddenBinary = "p" + "i"

const (
	runID       = "run-abc123"
	reviewDiff  = "diff --git a/retry.go b/retry.go\n--- a/retry.go\n+++ b/retry.go\n@@ -4 +4 @@\n-old\n+new\n"
	reviewTask  = "Review retry change"
	deadlineErr = `AGY_ERROR: {"short_error":"print timeout after 1m30s while the agent was waiting on 1 background task(s)","status":"DEADLINE_EXCEEDED","reason":"print_timeout"}`
)

type env struct {
	t         *testing.T
	agentDir  string
	repo      string
	llmURL    string
	fake      *portstest.Fake
	runner    *workertest.Runner
	agy       *worker.AgyWorker
	impl      *worker.ImplementWorker
	endpoints availability.Endpoints
	widgets   *worker.Widgets

	mu              sync.Mutex
	zaiUsed         float64
	ollamaRemaining float64
	geminiRemaining float64
	goUsed          float64
	quotaHits       map[string]int
	failedReview    bool
	agyFailure      *worker.Result
	agyResponse     string
	llmMarkdown     string
	llmOutcome      string
	llmStatus       int
	llmScript       func(index int, request map[string]any) string
	llmRequests     []map[string]any
	llmModel        string
	llmPrompt       string
	prompts         [][]string
	goLimited       bool
	onAgy           context.CancelFunc
	agyListing      string
}

func testPiInventory() []string {
	return []string{
		"zai/glm-5.3-flash",
		"ollama-cloud/mimo-v2.6-flash",
		"opencode-go/mimo-v2.6-flash",
		"zai/glm-5.4",
		"ollama-cloud/kimi-k2.7-code",
		"opencode-go/deepseek-v4.1-flash",
	}
}

func listModels(keys ...string) func(context.Context) ([]ports.Model, error) {
	models := make([]ports.Model, 0, len(keys))
	for _, key := range keys {
		provider, id, _ := strings.Cut(key, "/")
		models = append(models, ports.Model{Provider: provider, ID: id})
	}
	return func(context.Context) ([]ports.Model, error) { return models, nil }
}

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

const defaultAgyListing = "gemini-4-hydrogen-low\tGemini 4 Hydrogen Low\ngemini-4-carbon-medium\tGemini 4 Carbon Medium\n"

func newEnv(t *testing.T) *env {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	agentDir := t.TempDir()
	t.Setenv("ENDMIN_DIR", agentDir)
	repo := t.TempDir()
	e := &env{
		t:               t,
		agentDir:        agentDir,
		repo:            repo,
		zaiUsed:         0,
		ollamaRemaining: 8,
		agyListing:      defaultAgyListing,
		agyResponse:     "No actionable findings.",
	}
	e.startLLMServer()
	e.startQuotaServer()
	e.fake = portstest.New(agentDir, repo)
	e.fake.FindFn = func(provider, id string) (ports.ModelRef, bool) {
		return ports.ModelRef{Provider: provider, ID: id}, true
	}
	e.fake.APIKeyFn = func(context.Context, string) (string, error) {
		return "mock-key", nil
	}
	e.fake.AvailableFn = listModels(testPiInventory()...)
	e.runner = &workertest.Runner{}
	e.runner.Handler = e.exec
	e.widgets = worker.NewWidgets()
	shared := e.deps(testPrefs(), nil, nil)
	e.agy = worker.NewAgyWorker(shared)
	e.impl = worker.NewImplementWorker(shared)
	e.fake.SelectFn = func(_ context.Context, _ string, options []string) (string, bool) {
		e.mu.Lock()
		e.prompts = append(e.prompts, options)
		e.mu.Unlock()
		return options[0], true
	}
	return e
}

func (e *env) deps(models modelconfig.Config, escalator *router.Escalator, classifier *router.Classifier) worker.Deps {
	e.t.Helper()
	catalog := availability.NewAgyCatalog(worker.CommandRunner(e.runner))
	_, _ = catalog.Models(context.Background())
	e.runner.Reset()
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
		e.t.Setenv(modelconfig.APIKeyEnvName(name), "test-key")
	}
	return worker.Deps{
		Host:       e.fake,
		Runner:     e.runner,
		Agy:        catalog,
		Doer:       availability.DefaultDoer(),
		Endpoints:  e.endpoints,
		Store:      workflow.New(e.agentDir),
		Widgets:    e.widgets,
		Config:     worker.Config{Models: models},
		Escalator:  escalator,
		Classifier: classifier,
		Loop:       worker.NewReviewLoop(),
	}
}

func (e *env) agyHandoff(prompt string) string {
	body := e.agyResponse
	if strings.Contains(prompt, "implement schema") {
		if strings.Contains(body, "## Changes") {
			return body
		}
		return "## Changes\n" + body + "\n\n## Checks\nnone\n\nOUTCOME: done"
	}
	if strings.Contains(body, "## Verdict") {
		return body
	}
	return "## Verdict\napprove\n\n## Findings\n" + body + "\n\nOUTCOME: approve"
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
		if model, ok := request["model"].(string); ok {
			e.llmModel = model
		}
		if messages, ok := request["messages"].([]any); ok {
			for i := len(messages) - 1; i >= 0; i-- {
				message, _ := messages[i].(map[string]any)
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
			stage := llmStage(request)
			if markdown == "" {
				markdown = defaultLLMMarkdown(stage)
			}
			if outcome == "" {
				outcome = defaultLLMOutcome(stage)
			}
			reply = llmSubmit(markdown, outcome)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	e.t.Cleanup(srv.Close)
	e.llmURL = srv.URL
}

func llmStage(request map[string]any) string {
	names := map[string]bool{}
	tools, _ := request["tools"].([]any)
	enum := map[string]bool{}
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		function, _ := tool["function"].(map[string]any)
		name, _ := function["name"].(string)
		names[name] = true
		if name == "submit_output" {
			params, _ := function["parameters"].(map[string]any)
			properties, _ := params["properties"].(map[string]any)
			outcome, _ := properties["outcome"].(map[string]any)
			values, _ := outcome["enum"].([]any)
			for _, value := range values {
				text, _ := value.(string)
				enum[text] = true
			}
		}
	}
	switch {
	case names["write"] && names["bash"]:
		return "implement"
	case names["scout_files"] && enum["approve"]:
		return "review"
	case names["scout_files"]:
		return "discover"
	}
	return "discover"
}

func defaultLLMMarkdown(stage string) string {
	switch stage {
	case "implement":
		return "## Changes\nEdited retry.go.\n\n## Checks\ngo test ./...\n"
	case "review":
		return "## Verdict\napprove\n\n## Findings\nNo actionable findings.\n"
	}
	return "## Findings\nSee retry.go:4 and retry.go:40.\n\n## Paths\nretry.go\n"
}

func defaultLLMOutcome(stage string) string {
	switch stage {
	case "implement":
		return "done"
	case "review":
		return "approve"
	}
	return "advance"
}

func llmSubmit(markdown, outcome string) string {
	args, err := json.Marshal(map[string]string{"markdown": markdown, "outcome": outcome})
	if err != nil {
		return `{"choices":[]}`
	}
	return llmToolCall("call_submit", "submit_output", string(args))
}

func llmToolCall(id, name, arguments string) string {
	return fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, id, name, arguments)
}

func (e *env) llmModels() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.llmRequests))
	for _, request := range e.llmRequests {
		model, _ := request["model"].(string)
		out = append(out, model)
	}
	return out
}

func (e *env) lastLLMPrompt() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.llmPrompt
}

func (e *env) resetLLM() {
	e.mu.Lock()
	e.llmRequests = nil
	e.llmModel = ""
	e.llmPrompt = ""
	e.mu.Unlock()
}

func (e *env) startQuotaServer() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.quotaHits == nil {
			e.quotaHits = map[string]int{}
		}
		e.quotaHits[r.URL.Path]++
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
			if e.goLimited {
				_ = json.NewEncoder(w).Encode(map[string]any{"usage": map[string]any{"rolling": map[string]any{"status": "rate-limited"}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"usage": map[string]any{
					"rolling": map[string]any{"status": "ok", "percent": e.goUsed},
					"weekly":  map[string]any{"status": "ok", "percent": e.goUsed},
					"monthly": map[string]any{"status": "ok", "percent": e.goUsed},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	e.t.Cleanup(srv.Close)
	e.endpoints = availability.Endpoints{GLM: srv.URL + "/glm", Mimo: srv.URL + "/mimo", Go: srv.URL + "/go"}
}

func (e *env) hits() map[string]int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return maps.Clone(e.quotaHits)
}

func (e *env) exec(call workertest.Call) (worker.Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case call.Name == "agy" && call.Args[0] == "usage":
		return workertest.OK(fmt.Sprintf(`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":%v}]}]}}}`, e.geminiRemaining)), nil
	case call.Name == "agy" && call.Args[0] == "models":
		return workertest.OK(e.agyListing), nil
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
		return workertest.OK(e.repo), nil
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

func (e *env) promptLabels() [][]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.prompts)
}

func (e *env) resetPrompts() {
	e.mu.Lock()
	e.prompts = nil
	e.mu.Unlock()
}

func (e *env) stagedRun(state bool) string {
	t := e.t
	store := workflow.New(e.agentDir)
	run := store.RunDir(runID)
	must(t, store.WriteFile(filepath.Join(run, "cwd.txt"), []byte(e.repo), 0o600))
	if state {
		must(t, store.WriteFile(filepath.Join(run, "state.json"), []byte("{}"), 0o600))
	}
	must(t, store.WriteFile(filepath.Join(run, "04_execute", "output", "execution.md"), []byte("Test scope: retry.go"), 0o600))
	must(t, store.WriteFile(filepath.Join(store.Workspace(), "workers", "review.md"), []byte("REVIEW CONTRACT: review only."), 0o600))
	must(t, store.WriteFile(filepath.Join(store.Workspace(), "workers", "discover.md"), []byte("DISCOVER CONTRACT."), 0o600))
	return run
}

func reviewParams(paths ...string) worker.AgyParams {
	return worker.AgyParams{Prompt: reviewTask, Stage: "review", RunID: runID, ReviewPaths: paths}
}

func standaloneParams() worker.AgyParams {
	return worker.AgyParams{Prompt: "Audit the retry logic", Model: "gemini-4-hydrogen-low"}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func expectError(t *testing.T, err error, contains string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error containing %q, got nil", contains)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("error = %q, want it to contain %q", err.Error(), contains)
	}
}

func expectResultError(t *testing.T, res worker.ToolResult, err error, contains string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error containing %q, got result %+v", contains, res)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("error = %q, want it to contain %q", err.Error(), contains)
	}
}

func widgetLineCalls(e *env) [][]string {
	var out [][]string
	for _, call := range e.fake.Widgets {
		if call.Key == worker.WidgetKey {
			out = append(out, call.Lines)
		}
	}
	return out
}

func distinctLogMtimes(t *testing.T, agentDir string) {
	t.Helper()
	dir := worker.LogDirectory(agentDir)
	entries, err := os.ReadDir(dir)
	must(t, err)
	stamp := time.Now().Add(-time.Duration(len(entries)) * time.Second)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".log") {
			continue
		}
		must(t, os.Chtimes(filepath.Join(dir, entry.Name()), stamp, stamp))
		stamp = stamp.Add(time.Second)
	}
}

func nextMillisecond() {
	start := time.Now().UnixMilli()
	for time.Now().UnixMilli() == start {
		time.Sleep(20 * time.Microsecond)
	}
}

func lastWidgetLines(e *env) []string {
	calls := e.fake.Widgets
	if len(calls) == 0 {
		return []string{"missing"}
	}
	return calls[len(calls)-1].Lines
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
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init")
	return repo
}

func write(t *testing.T, path, content string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o700))
	must(t, os.WriteFile(path, []byte(content), 0o600))
}

func writeRun(t *testing.T, store workflow.Store, path, content string) {
	t.Helper()
	if store.FS != nil && store.FS.Contains(path) {
		must(t, store.WriteFile(path, []byte(content), 0o600))
		return
	}
	write(t, path, content)
}

func commitAll(t *testing.T, repo string) {
	t.Helper()
	git(t, repo, "add", "-A")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "snapshot")
}

func hasLabel(labels []string, prefix string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return strings.HasPrefix(label, prefix) })
}

func labelsFrom(options []string) []string {
	out := make([]string, 0, len(options))
	for _, option := range options {
		out = append(out, strings.SplitN(option, " — ", 2)[0])
	}
	return out
}
