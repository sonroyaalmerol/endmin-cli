package llm_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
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
			return submitReply("## Approach\nA\n\n## Decisions\nNone open.\n\n## Alternatives\nB\n\n## Risks\nC\n\n## Acceptance criteria\nD\n", "done")
		}
		return submitReply("## Approach\nA\n\n## Decisions\nNone open.\n\n## Alternatives\nB\n\n## Risks\nC\n\n## Acceptance criteria\nD\n", "advance")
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
			ToolCalls:  []spec.ToolCall{{Name: llm.AnswersTool, Arguments: `{"answers":[{"question":"in_scope","answer":"no","sure":true,"reason":"replans in Execute"}]}`}},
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
	if len(calls) != 2 || calls[1].ResponseFormat != nil || len(calls[1].Tools) != 1 || calls[1].Tools[0].Name != llm.AnswersTool {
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

func TestJudgeWalksPastARateLimitedModel(t *testing.T) {
	models := testkit.NewFakePorts("", "")
	var tried []string
	models.CompleteFn = func(_ context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
		tried = append(tried, req.Model.Key())
		if req.Model.ID == "rate-limited" {
			return spec.CompleteResponse{}, &llm.HTTPError{Status: 429}
		}
		return scopeTextReply(`{"answers":[{"question":"verdict","answer":"accept","sure":true,"reason":"fits the contract"}]}`), nil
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

func TestLoopReportsEachToolCallAndItsFailure(t *testing.T) {
	_, hts := newScript(t, func(index int, _ map[string]any) string {
		if index == 0 {
			return toolReply("call_a", llm.ReadFileToolName, `{"path":"missing.txt"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	var events []llm.LoopEvent
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *llm.Loop) {
		l.OnEvent = func(event llm.LoopEvent) { events = append(events, event) }
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %+v, want the call and its result", events)
	}
	start, result := events[0], events[1]
	if start.Kind != llm.LoopToolStart || start.ID != "call_a" || start.Text != `{"path":"missing.txt"}` {
		t.Fatalf("start = %+v", start)
	}
	if result.Kind != llm.LoopToolResult || result.ID != "call_a" || !result.Failed || result.Text == "" {
		t.Fatalf("result = %+v, want a failed result for the same call", result)
	}
}

func TestAnUnsureJudgeDoesNotSendAStageBack(t *testing.T) {
	for _, tc := range []struct {
		sure bool
		want spec.Verdict
	}{{false, spec.VerdictAccept}, {true, spec.VerdictRevise}} {
		models := testkit.NewFakePorts("", "")
		models.CompleteFn = func(context.Context, spec.CompleteRequest) (spec.CompleteResponse, error) {
			return scopeTextReply(fmt.Sprintf(`{"answers":[{"question":"verdict","answer":"revise","sure":%t,"reason":"misses a step"}]}`, tc.sure)), nil
		}
		checker := llm.NewScopeChecker(scopeConfig("zai/working"), models)
		verdict, _, err := checker.Judge(t.Context(), "Refactor the scheduler", scopeOutput())
		if err != nil || verdict != tc.want {
			t.Fatalf("sure=%v: verdict = %q, %v; want %q", tc.sure, verdict, err, tc.want)
		}
	}
}
