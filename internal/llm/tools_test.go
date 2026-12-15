package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoopRunsTheBuiltinTools(t *testing.T) {
	workspace := t.TempDir()
	steps := []struct {
		tool string
		args string
	}{
		{llm.WriteToolName, `{"path":"pkg/a.txt","content":"alpha\nbeta\nalpha\n"}`},
		{llm.ReadFileToolName, `{"path":"pkg/a.txt","offset":2,"limit":1}`},
		{llm.EditFileToolName, `{"path":"pkg/a.txt","old":"beta","new":"gamma"}`},
		{llm.GrepSearchToolName, `{"pattern":"alpha","path":"pkg"}`},
		{llm.GlobFilesToolName, `{"pattern":"*.txt","path":"pkg"}`},
		{llm.ListToolName, `{"path":"pkg"}`},
		{llm.BashToolName, `{"command":"printf out; printf err >&2; exit 3"}`},
	}
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index < len(steps) {
			return toolReply(indexString(index), steps[index].tool, steps[index].args)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) { l.Gate = llm.AllowAll })
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(len(steps)))
	if len(results) != len(steps) {
		t.Fatalf("tool results = %d, want %d", len(results), len(steps))
	}
	for index, want := range map[int]string{
		0: "wrote pkg/a.txt (17 bytes)",
		1: "beta",
		2: "replaced 1 occurrence(s)",
		3: "pkg/a.txt:1:alpha",
		4: "pkg/a.txt",
		5: "a.txt",
		6: "exit code: 3",
	} {
		if !strings.Contains(results[index], want) {
			t.Errorf("result %d = %q, want %q", index, results[index], want)
		}
	}
	if !strings.Contains(results[3], "pkg/a.txt:3:alpha") {
		t.Errorf("grep result = %q", results[3])
	}
	if !strings.Contains(results[6], "out") || !strings.Contains(results[6], "err") {
		t.Errorf("bash result = %q", results[6])
	}
	data, err := os.ReadFile(filepath.Join(workspace, "pkg", "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "alpha\ngamma\nalpha\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestLoopRejectsAnAmbiguousEdit(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("x\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("edit", llm.EditFileToolName, `{"path":"a.txt","old":"x","new":"y"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) { l.Gate = llm.AllowAll })
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], "occurs 2 times") {
		t.Fatalf("tool results = %v", results)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "x\nx\n" {
		t.Fatalf("file = %q, want it unchanged", data)
	}
}

func indexString(index int) string {
	return "call_" + string(rune('a'+index))
}

func TestWorkspaceTools(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "outside.txt"), []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tools, err := llm.WorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(tools))
	index := make(map[string]llm.Tool, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
		index[tool.Name] = tool
	}
	want := []string{
		llm.ListToolName,
		llm.WriteToolName,
		llm.BashToolName,
		llm.ReadFileToolName,
		llm.GlobFilesToolName,
		llm.GrepSearchToolName,
		llm.EditFileToolName,
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	out, err := index[llm.ReadFileToolName].Run(context.Background(), json.RawMessage(`{"path":"a.txt"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "alpha") {
		t.Fatalf("read = %q", out)
	}
	if _, err := index[llm.ReadFileToolName].Run(context.Background(), json.RawMessage(`{"path":"../outside.txt"}`)); !errors.Is(err, llm.ErrPathEscape) {
		t.Fatalf("escape error = %v", err)
	}
	if _, err := llm.WorkspaceTools(filepath.Join(parent, "missing")); !errors.Is(err, llm.ErrNoWorkspace) {
		t.Fatalf("missing root error = %v", err)
	}
}

func TestLoopForcesASubmitAfterPlainText(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return textReply("I am done thinking.")
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	output, err := loop.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Outcome != spec.OutcomeAdvance {
		t.Fatalf("output = %+v", output)
	}
	if srv.count() != 2 {
		t.Fatalf("requests = %d, want 2", srv.count())
	}
	choice, ok := srv.request(1)["tool_choice"].(map[string]any)
	if !ok || choice["type"] != "function" {
		t.Fatalf("tool_choice = %v", srv.request(1)["tool_choice"])
	}
	function, _ := choice["function"].(map[string]any)
	if function["name"] != llm.SubmitToolName {
		t.Fatalf("forced tool = %v, want %s", function["name"], llm.SubmitToolName)
	}
	if srv.request(0)["tool_choice"] != "auto" {
		t.Fatalf("the first call must let the model choose: %v", srv.request(0)["tool_choice"])
	}
}

func TestLoopRepairsAnInvalidSubmission(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return submitReply("## Findings\nonly findings\n", "advance")
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 {
		t.Fatalf("tool results = %v", results)
	}
	for _, want := range []string{"missing heading \"Paths\"", "Findings", "Paths"} {
		if !strings.Contains(results[0], want) {
			t.Fatalf("repair text = %q, want %q", results[0], want)
		}
	}
}

func TestLoopRejectsADisallowedOutcome(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return submitReply("## Approach\nA\n\n## Alternatives\nB\n\n## Risks\nC\n\n## Acceptance criteria\nD\n", "done")
		}
		return submitReply("## Approach\nA\n\n## Alternatives\nB\n\n## Risks\nC\n\n## Acceptance criteria\nD\n", "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDesign, nil)
	output, err := loop.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if output.Outcome != spec.OutcomeAdvance {
		t.Fatalf("output = %+v", output)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], "outcome \"done\" not allowed") {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopStopsAfterTheRepairBudget(t *testing.T) {
	srv, hts := newScript(t, func(int, map[string]any) string {
		return submitReply("## Findings\nonly findings\n", "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	_, err := loop.Run(context.Background())
	if !errors.Is(err, spec.ErrInvalidOutput) {
		t.Fatalf("err = %v, want pipeline.ErrInvalidOutput", err)
	}
	if srv.count() != 3 {
		t.Fatalf("requests = %d, want 3 (two repairs then a stop)", srv.count())
	}
}

func TestLoopRejectsAMalformedSubmission(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("bad", llm.SubmitToolName, `{"markdown":42}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], "arguments are not valid") {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopReturnsUnknownToolCallsToTheModel(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("unknown", "teleport", `{}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(1))
	if len(results) != 1 || !strings.Contains(results[0], llm.ErrUnknownTool.Error()) {
		t.Fatalf("tool results = %v", results)
	}
}

func TestChainGlobsAndDiagnostics(t *testing.T) {
	inv := llm.NewModelSet([]spec.Model{
		{Provider: "opencode-go", ID: "kimi-k2.6"},
		{Provider: "ollama-cloud", ID: "kimi-k2.6"},
		{Provider: "ollama-cloud", ID: "glm-5"},
	}, nil, []spec.Model{{ID: "gemini-pro"}, {ID: "gemini-flash"}}, nil)
	for _, tt := range []struct {
		name               string
		prefs, want, stale []string
		gap                bool
	}{
		{"glob", []string{"opencode-go/kimi-k2.6", "ollama-cloud/*"}, []string{"opencode-go/kimi-k2.6", "ollama-cloud/kimi-k2.6", "ollama-cloud/glm-5"}, nil, false},
		{"stale", []string{"opencode-go/kimi-k2.6", "ollama-cloud/kimi-k3.1-pro"}, []string{"opencode-go/kimi-k2.6"}, []string{"ollama-cloud/kimi-k3.1-pro"}, true},
		{"omitted", []string{"opencode-go/*"}, []string{"opencode-go/kimi-k2.6"}, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			keys, missing := inv.Candidates(spec.Implementer, tt.prefs)
			if missing != nil || !slices.Equal(keys, tt.want) || !slices.Equal(inv.Stale(tt.prefs, false), tt.stale) || inv.ProviderGap("ollama-cloud", keys) != tt.gap {
				t.Fatalf("keys=%v missing=%v stale=%v gap=%v", keys, missing, inv.Stale(tt.prefs, false), inv.ProviderGap("ollama-cloud", keys))
			}
			notes := inv.ChainNotes(spec.Implementer, tt.prefs, keys, []string{"ollama-cloud"})
			if tt.gap != slices.Contains(notes, "config: no ollama-cloud models in implementer chain") {
				t.Fatalf("notes=%v", notes)
			}
		})
	}
	keys, missing := inv.AgyCandidates(spec.Reviewer, []string{"gemini-*", "gemini-pro"})
	if missing != nil || !slices.Equal(keys, []string{"antigravity/gemini-pro", "antigravity/gemini-flash"}) || len(inv.Stale([]string{"gemini-*"}, true)) != 0 {
		t.Fatalf("bare globs: keys=%v missing=%v", keys, missing)
	}
	if notes := inv.ChainNotes(spec.Implementer, nil, nil, []string{"ollama-cloud"}); len(notes) != 0 {
		t.Fatalf("default chain notes=%v", notes)
	}
}

func TestWorkspaceMountServesTheStoreReadOnly(t *testing.T) {
	agentDir := t.TempDir()
	prefix := filepath.Join(agentDir, "workflows", "workflow")
	db, err := base.OpenDB(filepath.Join(agentDir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fsys, err := workflow.NewVFS(db, prefix, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	taskPath := filepath.Join(prefix, "runs", "run-abc123", "task.md")
	if err := fsys.WriteFile(taskPath, []byte("alpha\nbeta\nalpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	steps := []struct {
		tool string
		args string
	}{
		{llm.ReadFileToolName, fmt.Sprintf(`{"path":%q,"offset":2,"limit":1}`, taskPath)},
		{llm.ListToolName, fmt.Sprintf(`{"path":%q}`, filepath.Dir(taskPath))},
		{llm.GrepSearchToolName, fmt.Sprintf(`{"pattern":"beta","path":%q}`, filepath.Join(prefix, "runs"))},
		{llm.GlobFilesToolName, fmt.Sprintf(`{"pattern":"*.md","path":%q}`, filepath.Join(prefix, "runs", "run-abc123"))},
		{llm.EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"alpha","new":"gamma"}`, taskPath)},
		{llm.WriteToolName, fmt.Sprintf(`{"path":%q,"content":"gone"}`, taskPath)},
	}
	srv, hts := newScript(t, func(index int, _ map[string]any) string {
		if index < len(steps) {
			return toolReply(indexString(index), steps[index].tool, steps[index].args)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *llm.Loop) {
		l.Gate = llm.AllowAll
		l.Mount = llm.WithMount(prefix, fsys)
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := toolMessages(t, srv.request(len(steps)))
	if len(results) != len(steps) {
		t.Fatalf("tool results = %d, want %d", len(results), len(steps))
	}
	for index, want := range map[int]string{
		0: "beta",
		1: "task.md",
		2: "task.md:2:beta",
		3: "task.md",
		4: "read-only",
		5: "read-only",
	} {
		if !strings.Contains(results[index], want) {
			t.Errorf("result %d = %q, want %q", index, results[index], want)
		}
	}
	data, err := fsys.ReadFile(taskPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "alpha\nbeta\nalpha\n" {
		t.Fatalf("mounted file changed: %q", data)
	}
}

const (
	turnContract = "Design names the chosen approach and its trade-offs."
	turnSummary  = `read {"path":"design.md"}`
)

func TestTurnReturnsDrift(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var calls []spec.CompleteRequest
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		calls = append(calls, req)
		return scopeTextReply(`{"inScope":false,"reason":"edits the project source in Design"}`), nil
	}
	checker := llm.NewScopeChecker(scopeConfig("zai/scope-model"), models)
	inScope, reason, err := checker.Turn(t.Context(), "design", turnContract, turnSummary)
	if err != nil {
		t.Fatal(err)
	}
	if inScope || reason != "edits the project source in Design" {
		t.Fatalf("turn = %v %q, want drift with the reason", inScope, reason)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	if calls[0].Model != (spec.ModelRef{Provider: "zai", ID: "scope-model"}) {
		t.Fatalf("model = %+v", calls[0].Model)
	}
	if calls[0].ResponseFormat == nil || calls[0].ResponseFormat.Type != "json_schema" || !calls[0].ResponseFormat.Strict {
		t.Fatalf("response format = %+v, want a strict json schema", calls[0].ResponseFormat)
	}
	if calls[0].SystemPrompt != llm.ScopeTurnSystemPrompt {
		t.Fatalf("system prompt = %q, want the turn prompt", calls[0].SystemPrompt)
	}
	text := calls[0].Messages[0].Content
	for _, want := range []string{"Stage: design", turnContract, turnSummary} {
		if !strings.Contains(text, want) {
			t.Fatalf("content = %q, want %q", text, want)
		}
	}
}

func TestTurnFallsBackToAToolCall(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var calls []spec.CompleteRequest
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		calls = append(calls, req)
		if req.ResponseFormat != nil {
			return spec.CompleteResponse{}, &llm.HTTPError{Status: 400}
		}
		return spec.CompleteResponse{
			StopReason: "tool_calls",
			ToolCalls:  []spec.ToolCall{{Name: llm.ScopeTool, Arguments: `{"inScope":false,"reason":"replans in Execute"}`}},
		}, nil
	}
	checker := llm.NewScopeChecker(scopeConfig("zai/scope-model"), models)
	inScope, reason, err := checker.Turn(t.Context(), "execute", turnContract, turnSummary)
	if err != nil {
		t.Fatal(err)
	}
	if inScope || reason != "replans in Execute" {
		t.Fatalf("turn = %v %q, want the tool-call drift", inScope, reason)
	}
	if len(calls) != 2 || calls[1].ResponseFormat != nil || len(calls[1].Tools) != 1 || calls[1].Tools[0].Name != llm.ScopeTool {
		t.Fatalf("fallback calls = %+v", calls)
	}
}

func TestTurnIsInScopeAndNotifiesOnceWithoutAScopeModel(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var notices []string
	checker := llm.NewScopeChecker(spec.ModelConfig{}, models)
	checker.Notify = func(msg string) { notices = append(notices, msg) }
	for call := range 2 {
		inScope, reason, err := checker.Turn(t.Context(), "plan", turnContract, turnSummary)
		if err != nil {
			t.Fatal(err)
		}
		if !inScope || reason != llm.ScopeVerdictReasonUnavailable {
			t.Fatalf("call %d: turn = %v %q, want in-scope with the unavailable reason", call, inScope, reason)
		}
	}
	if !slices.Equal(notices, []string{llm.ScopeVerdictReasonUnavailable}) {
		t.Fatalf("notices = %v, want exactly one", notices)
	}
}

func scopeTextReply(text string) spec.CompleteResponse {
	return spec.CompleteResponse{StopReason: "stop", Content: []spec.ContentBlock{{Type: "text", Text: text}}}
}

func scopeConfig(models ...string) spec.ModelConfig {
	if len(models) == 0 {
		return spec.ModelConfig{}
	}
	return spec.ModelConfig{Roles: map[spec.Role][]string{spec.Classifier: models}}
}

func scopeOutput() spec.StageOutput {
	return spec.StageOutput{
		Stage:    spec.StageDesign,
		Outcome:  spec.OutcomeAdvance,
		Markdown: "## Decision\nUse approach B.\n",
	}
}

func TestJudgeReturnsAReviseVerdict(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var calls []spec.CompleteRequest
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		calls = append(calls, req)
		return scopeTextReply(`{"verdict":"revise","reason":"  cite the failing tests  "}`), nil
	}
	checker := llm.NewScopeChecker(scopeConfig("zai/scope-model"), models)
	verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
	if err != nil {
		t.Fatal(err)
	}
	if verdict != spec.VerdictRevise || reason != "cite the failing tests" {
		t.Fatalf("verdict = %q %q, want revise with the reason", verdict, reason)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	if calls[0].Model != (spec.ModelRef{Provider: "zai", ID: "scope-model"}) {
		t.Fatalf("model = %+v", calls[0].Model)
	}
	if calls[0].ResponseFormat == nil || calls[0].ResponseFormat.Type != "json_schema" || !calls[0].ResponseFormat.Strict {
		t.Fatalf("response format = %+v, want a strict json schema", calls[0].ResponseFormat)
	}
}

func TestJudgeAcceptsAndNotifiesOnceWithoutAScopeModel(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var notices []string
	checker := llm.NewScopeChecker(spec.ModelConfig{}, models)
	checker.Notify = func(msg string) { notices = append(notices, msg) }
	for call := range 2 {
		verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
		if err != nil {
			t.Fatal(err)
		}
		if verdict != spec.VerdictAccept || reason != llm.ScopeVerdictReasonUnavailable {
			t.Fatalf("call %d: verdict = %q %q, want accept with the unavailable reason", call, verdict, reason)
		}
	}
	if !slices.Equal(notices, []string{llm.ScopeVerdictReasonUnavailable}) {
		t.Fatalf("notices = %v, want exactly one", notices)
	}
}

func TestJudgeWalksPastARateLimitedModel(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var tried []string
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		tried = append(tried, req.Model.Key())
		if req.Model.ID == "rate-limited" {
			return spec.CompleteResponse{}, &llm.HTTPError{Status: 429}
		}
		return scopeTextReply(`{"verdict":"accept","reason":"fits the contract"}`), nil
	}
	checker := llm.NewScopeChecker(scopeConfig("zai/rate-limited", "zai/working"), models)
	verdict, reason, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
	if err != nil {
		t.Fatal(err)
	}
	if verdict != spec.VerdictAccept || reason != "fits the contract" {
		t.Fatalf("verdict = %q %q, want the second model's verdict", verdict, reason)
	}
	if !slices.Equal(tried, []string{"zai/rate-limited", "zai/working"}) {
		t.Fatalf("tried = %v, want the ordered pair", tried)
	}
}

type request struct {
	Path   string
	Query  string
	Count  string
	Token  string
	Accept string
}

func serve(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func TestSearchBrave(t *testing.T) {
	seen := make(chan request, 1)
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		seen <- request{Query: r.URL.Query().Get("q"), Count: r.URL.Query().Get("count"), Token: r.Header.Get("X-Subscription-Token"), Accept: r.Header.Get("Accept")}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"web":{"results":[{"title":"Go &amp; More","url":"https://go.dev/","description":"The <b>Go</b> language"}]}}`)
	})
	client := llm.NewWebClient()
	client.BraveURL = server.URL
	client.Env = func(string) string { return "secret" }
	text, err := client.Search(context.Background(), "go", 7)
	if err != nil {
		t.Fatal(err)
	}
	if text != "1. Go & More\n   https://go.dev/\n   The Go language" {
		t.Fatalf("search text = %q", text)
	}
	got := <-seen
	if got.Query != "go" || got.Count != "7" {
		t.Fatalf("request = %+v", got)
	}
	if got.Token != "secret" {
		t.Fatalf("token = %q", got.Token)
	}
	if !strings.Contains(got.Accept, "application/json") {
		t.Fatalf("accept = %q", got.Accept)
	}
}

func TestSearchDDG(t *testing.T) {
	seen := make(chan request, 1)
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		seen <- request{Query: r.URL.Query().Get("q")}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2F&amp;rut=abc">Go &amp; More</a><a class="result__snippet" href="https://go.dev/">The <b>Go</b> language &amp; tools</a></div>`)
	})
	client := llm.NewWebClient()
	client.DDGURL = server.URL
	client.Env = func(string) string { return "" }
	text, err := client.Search(context.Background(), "golang", 3)
	if err != nil {
		t.Fatal(err)
	}
	if text != "1. Go & More\n   https://go.dev/\n   The Go language & tools" {
		t.Fatalf("search text = %q", text)
	}
	if got := <-seen; got.Query != "golang" {
		t.Fatalf("query = %q", got.Query)
	}
}

func TestSearchDDGCapsCount(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<a class="result__a" href="https://a.test/">A</a><a class="result__snippet">a</a><a class="result__a" href="https://b.test/">B</a><a class="result__snippet">b</a><a class="result__a" href="https://c.test/">C</a><a class="result__snippet">c</a><a class="result__a" href="https://d.test/">D</a><a class="result__snippet">d</a>`)
	})
	client := llm.NewWebClient()
	client.DDGURL = server.URL
	client.Env = func(string) string { return "" }
	text, err := client.Search(context.Background(), "letters", 2)
	if err != nil {
		t.Fatal(err)
	}
	if text != "1. A\n   https://a.test/\n   a\n2. B\n   https://b.test/\n   b" {
		t.Fatalf("search text = %q", text)
	}
	if got := strings.Count(text, "\n   https://"); got != 2 {
		t.Fatalf("results = %d", got)
	}
}

func TestSearchEnvSelectsBackend(t *testing.T) {
	paths := make(chan string, 2)
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		switch r.URL.Path {
		case "/brave":
			_, _ = fmt.Fprint(w, `{"web":{"results":[{"title":"Brave","url":"https://brave.test/","description":"brave hit"}]}}`)
		default:
			_, _ = fmt.Fprint(w, `<a class="result__a" href="https://ddg.test/">DDG</a><a class="result__snippet">ddg hit</a>`)
		}
	})
	client := llm.NewWebClient()
	client.BraveURL = server.URL + "/brave"
	client.DDGURL = server.URL + "/ddg"
	client.Env = func(string) string { return "" }
	text, err := client.Search(context.Background(), "q", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "ddg hit") {
		t.Fatalf("search text = %q", text)
	}
	if got := <-paths; got != "/ddg" {
		t.Fatalf("path = %q", got)
	}
	client.Env = func(string) string { return "secret" }
	text, err = client.Search(context.Background(), "q", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "brave hit") {
		t.Fatalf("search text = %q", text)
	}
	if got := <-paths; got != "/brave" {
		t.Fatalf("path = %q", got)
	}
}

func TestSearchClampsCount(t *testing.T) {
	counts := make(chan string, 2)
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		counts <- r.URL.Query().Get("count")
		_, _ = fmt.Fprint(w, `{"web":{"results":[{"title":"A","url":"https://a.test/","description":"a"}]}}`)
	})
	client := llm.NewWebClient()
	client.BraveURL = server.URL
	client.Env = func(string) string { return "secret" }
	if _, err := client.Search(context.Background(), "a", 99); err != nil {
		t.Fatal(err)
	}
	if got := <-counts; got != "10" {
		t.Fatalf("count = %q", got)
	}
	if _, err := client.Search(context.Background(), "a", 0); err != nil {
		t.Fatal(err)
	}
	if got := <-counts; got != "5" {
		t.Fatalf("count = %q", got)
	}
}

func TestSearchEmptyQuery(t *testing.T) {
	client := llm.NewWebClient()
	if _, err := client.Search(context.Background(), "   ", 5); !errors.Is(err, llm.ErrWebEmptyQuery) {
		t.Fatalf("error = %v, want ErrEmptyQuery", err)
	}
}

func TestSearchNoResults(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><body>nothing here</body></html>`)
	})
	client := llm.NewWebClient()
	client.DDGURL = server.URL
	client.Env = func(string) string { return "" }
	if _, err := client.Search(context.Background(), "missing", 5); !errors.Is(err, llm.ErrWebNoResults) {
		t.Fatalf("error = %v, want ErrNoResults", err)
	}
}

func TestFetchHTML(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<html><head><style>.x{color:red}</style><script>alert("script-content")</script></head><body><h1>Hello World</h1><p>A &amp; B</p><p>style-content</p></body></html>`)
	})
	client := llm.NewWebClient()
	text, err := client.Fetch(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Hello World") || !strings.Contains(text, "A & B") {
		t.Fatalf("text = %q", text)
	}
	if strings.Contains(text, "script-content") || strings.Contains(text, "color:red") {
		t.Fatalf("text keeps script or style content: %q", text)
	}
}

func TestFetchStatus(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	client := llm.NewWebClient()
	if _, err := client.Fetch(context.Background(), server.URL); !errors.Is(err, llm.ErrWebStatus) {
		t.Fatalf("error = %v, want ErrStatus", err)
	}
}

func TestFetchScheme(t *testing.T) {
	client := llm.NewWebClient()
	if _, err := client.Fetch(context.Background(), "file:///etc/passwd"); !errors.Is(err, llm.ErrWebScheme) {
		t.Fatalf("error = %v, want ErrScheme", err)
	}
}

func TestFetchTruncates(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprint(w, "0123456789ABCDEF")
	})
	client := llm.NewWebClient()
	client.MaxText = 10
	text, err := client.Fetch(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if text != "0123456789\n[truncated]" {
		t.Fatalf("text = %q", text)
	}
}

func TestFetchCancelled(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "body")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := llm.NewWebClient()
	if _, err := client.Fetch(ctx, server.URL); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestTools(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/page" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<html><body><p>Page body</p></body></html>`)
			return
		}
		_, _ = fmt.Fprint(w, `<a class="result__a" href="https://go.dev/">Go</a><a class="result__snippet">language</a>`)
	})
	client := llm.NewWebClient()
	client.DDGURL = server.URL + "/search"
	client.Env = func(string) string { return "" }
	tools := client.Tools()
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(tools))
	}
	index := map[string]int{}
	for i, tool := range tools {
		index[tool.Name] = i
		if len(tool.Parameters) == 0 {
			t.Fatalf("%s has no schema", tool.Name)
		}
	}
	search, ok := index[llm.WebSearchToolName]
	if !ok {
		t.Fatalf("tools = %v, want %s", index, llm.WebSearchToolName)
	}
	fetch, ok := index[llm.WebFetchToolName]
	if !ok {
		t.Fatalf("tools = %v, want %s", index, llm.WebFetchToolName)
	}
	text, err := tools[search].Run(context.Background(), []byte(`{"query":"go","count":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "https://go.dev/") {
		t.Fatalf("search text = %q", text)
	}
	text, err = tools[fetch].Run(context.Background(), []byte(`{"url":"`+server.URL+`/page"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Page body") {
		t.Fatalf("fetch text = %q", text)
	}
}
