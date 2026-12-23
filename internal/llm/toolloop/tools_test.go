package toolloop_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func TestMain(m *testing.M) {
	sandbox.Main()
	gorun.Main()
	os.Exit(m.Run())
}

const writeFileGoCode = `package main

import "os"

func main() {
	if err := os.WriteFile("out.txt", []byte("hello"), 0o600); err != nil {
		panic(err)
	}
}
`

type runScriptToolInput struct {
	Code      string   `json:"code"`
	Args      []string `json:"args,omitempty"`
	Stdin     string   `json:"stdin,omitempty"`
	Write     bool     `json:"write,omitempty"`
	TimeoutMS int      `json:"timeoutMs,omitempty"`
}

func callInlineScript(t *testing.T, workspace string, input runScriptToolInput, mutate func(*toolloop.Loop)) (*recorder[wireRequest], *toolloop.Loop) {
	t.Helper()
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("call_go", toolloop.RunScriptToolName, string(encoded))
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	return srv, testLoop(t, hts.URL, workspace, spec.StageDiscover, mutate)
}

func TestLoopRunScriptReadOnlySkipsTheGate(t *testing.T) {
	workspace := t.TempDir()
	srv, loop := callInlineScript(t, workspace, runScriptToolInput{Code: "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hello from go\")\n}\n"}, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], "hello from go") || !strings.Contains(results[0], "exit code: 0") {
		t.Fatalf("tool results = %v, want read-only stdout and exit code 0 without a gate", results)
	}
}

func TestLoopRunScriptReadOnlyRefusesFileWrites(t *testing.T) {
	workspace := t.TempDir()
	var failed bool
	srv, loop := callInlineScript(t, workspace, runScriptToolInput{Code: writeFileGoCode}, func(l *toolloop.Loop) {
		l.OnEvent = func(e toolloop.LoopEvent) {
			if e.Kind == toolloop.LoopToolResult && e.Name == toolloop.RunScriptToolName {
				failed = e.Failed
			}
		}
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if !failed || len(results) != 1 || !strings.Contains(results[0], "exit code: 1") {
		t.Fatalf("tool results = %v, want a failed read-only script", results)
	}
	if _, err := os.Stat(filepath.Join(workspace, "out.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("out.txt exists after a read-only run: %v", err)
	}
}

func TestLoopRunScriptWriteRequiresTheGate(t *testing.T) {
	workspace := t.TempDir()
	srv, loop := callInlineScript(t, workspace, runScriptToolInput{Code: "package main\n\nfunc main() {}\n", Write: true}, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], toolloop.ErrToolNotPermitted.Error()) {
		t.Fatalf("tool results = %v, want the gate to refuse a write with %q", results, toolloop.ErrToolNotPermitted)
	}
}

func TestLoopRunScriptWriteHitsTheGateAndWrites(t *testing.T) {
	workspace := t.TempDir()
	gated := 0
	if err := os.WriteFile(filepath.Join(workspace, "out.txt"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	const rewrite = `b, err := os.ReadFile("out.txt")
if err != nil { panic(err) }
if err := os.WriteFile("out.txt", bytes.ReplaceAll(b, []byte("old"), []byte("hello")), 0600); err != nil { panic(err) }`
	srv, loop := callInlineScript(t, workspace, runScriptToolInput{Code: rewrite, Write: true}, func(l *toolloop.Loop) {
		l.Gate = func(context.Context, llm.ToolCall) error {
			gated++
			return nil
		}
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gated != 1 {
		t.Fatalf("gate calls = %d, want 1", gated)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], "exit code: 0") {
		t.Fatalf("tool results = %v, want a successful write", results)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "out.txt"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("out.txt = %q, err %v; want hello", data, err)
	}
}

func TestLoopRunScriptTimeoutReportsTheKill(t *testing.T) {
	workspace := t.TempDir()
	srv, loop := callInlineScript(t, workspace, runScriptToolInput{Code: "package main\n\nfunc main() {\n\tfor {\n\t}\n}\n", TimeoutMS: 500}, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], "command killed: timeout") {
		t.Fatalf("tool results = %v, want command killed: timeout", results)
	}
}

func TestLoopRunsTheBuiltinTools(t *testing.T) {
	workspace := t.TempDir()
	steps := []struct {
		tool string
		args string
	}{
		{toolloop.WriteToolName, `{"path":"pkg/a.txt","content":"alpha\nbeta\nalpha\n"}`},
		{toolloop.ReadFileToolName, `{"path":"pkg/a.txt","offset":2,"limit":1}`},
		{toolloop.EditFileToolName, `{"path":"pkg/a.txt","old":"beta","new":"gamma"}`},
		{toolloop.GrepSearchToolName, `{"pattern":"alpha","path":"pkg"}`},
		{toolloop.GlobFilesToolName, `{"pattern":"*.txt","path":"pkg"}`},
		{toolloop.ListToolName, `{"path":"pkg"}`},
		{toolloop.BashToolName, `{"command":"printf out; printf err >&2; exit 3"}`},
	}
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index < len(steps) {
			return toolReply(indexString(index), steps[index].tool, steps[index].args)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) { l.Gate = toolloop.AllowAll })
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(len(steps)).toolResults()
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
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("edit", toolloop.EditFileToolName, `{"path":"a.txt","old":"x","new":"y"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) { l.Gate = toolloop.AllowAll })
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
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

func TestLoopNudgesWithTheSameToolsAfterPlainText(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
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
	if !srv.request(0).autoChoice() || !srv.request(1).autoChoice() {
		t.Fatalf("tool_choice = %s and %s, want both auto so the cached prefix stays the same", srv.request(0).ToolChoice, srv.request(1).ToolChoice)
	}
	if !sameTools(srv.request(0), srv.request(1)) {
		t.Fatalf("tools on the nudge = %v, want the same list as the first call %v", srv.request(1).Tools, srv.request(0).Tools)
	}
	if len(srv.request(1).toolNames(t)) < 2 {
		t.Fatalf("tools on the nudge = %v, want every loop tool offered", srv.request(1).toolNames(t))
	}
}

func TestLoopNormalizesAToolCallIDReturnedByANudge(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		switch index {
		case 0, 2:
			return toolReply("call_a", toolloop.ListToolName, `{"path":"."}`)
		case 1:
			return textReply("I am done thinking.")
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if srv.count() != 4 {
		t.Fatalf("requests = %d, want 4: a tool call, a prose answer, a nudged tool call and a submission", srv.count())
	}
	var callIDs, resultIDs []string
	for _, message := range srv.request(3).Messages {
		for _, call := range message.ToolCalls {
			callIDs = append(callIDs, call.ID)
		}
		if message.Role == "tool" {
			resultIDs = append(resultIDs, message.ToolCallID)
		}
	}
	if len(callIDs) != 2 || len(resultIDs) != 2 {
		t.Fatalf("call ids = %v, result ids = %v, want two of each: the list tool must have run on both calls", callIDs, resultIDs)
	}
	if callIDs[1] == "call_a" {
		t.Fatalf("nudged call id = %q, want a fresh id because call_a was already used", callIDs[1])
	}
	if resultIDs[1] != callIDs[1] {
		t.Fatalf("tool result id = %q, want it to match the assistant call id %q", resultIDs[1], callIDs[1])
	}
}

func TestLoopForcesASubmitAfterASecondProseAnswer(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index < 2 {
			return textReply("I am still thinking.")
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
	if srv.count() != 3 {
		t.Fatalf("requests = %d, want 3", srv.count())
	}
	if !srv.request(1).autoChoice() {
		t.Fatalf("the first nudge must let the model choose: %s", srv.request(1).ToolChoice)
	}
	if got := srv.request(2).forcedTool(); got != toolloop.SubmitToolName {
		t.Fatalf("forced tool after the second prose answer = %q, want %s", got, toolloop.SubmitToolName)
	}
	for i := 1; i < srv.count(); i++ {
		if !sameTools(srv.request(0), srv.request(i)) {
			t.Fatalf("tools on request %d = %v, want the same list as the first call %v", i, srv.request(i).Tools, srv.request(0).Tools)
		}
	}
}

func TestLoopOffersTheSameToolsOnEveryRequest(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		switch index {
		case 0:
			return toolReply("read", toolloop.ListToolName, `{"path":"."}`)
		case 1, 2:
			return textReply("I am done thinking.")
		case 3:
			return submitReply("no headings at all", "advance")
		default:
			return submitReply(discoverMarkdown(), "advance")
		}
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) { l.MaxTurns = 2 })
	output, err := loop.Run(context.Background())
	if err != nil || output.Outcome != spec.OutcomeAdvance {
		t.Fatalf("output = %+v, err = %v", output, err)
	}
	if srv.count() != 5 {
		t.Fatalf("requests = %d, want 5", srv.count())
	}
	for i := 1; i < srv.count(); i++ {
		if !sameTools(srv.request(0), srv.request(i)) {
			t.Fatalf("tools on request %d = %v, want the same list as the first call %v", i, srv.request(i).Tools, srv.request(0).Tools)
		}
	}
}

func TestLoopRepairsAnInvalidSubmission(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return submitReply("## Findings\nonly findings\n", "advance")
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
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
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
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
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], "outcome \"done\" not allowed") {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopStopsWhenTheSameSubmissionIsRejectedAgain(t *testing.T) {
	srv, hts := newScript(t, func(int, wireRequest) string {
		return submitReply("## Findings\nonly findings\n", "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	_, err := loop.Run(context.Background())
	if !errors.Is(err, spec.ErrInvalidOutput) {
		t.Fatalf("err = %v, want pipeline.ErrInvalidOutput", err)
	}
	if srv.count() != 2 {
		t.Fatalf("requests = %d, want 2 (one repair then a stop on the repeated rejection)", srv.count())
	}
}

func TestLoopRejectsAMalformedSubmission(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("bad", toolloop.SubmitToolName, `{"markdown":42}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], "arguments are not valid") {
		t.Fatalf("tool results = %v", results)
	}
}

func TestLoopReturnsUnknownToolCallsToTheModel(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("unknown", "teleport", `{}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, nil)
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], toolloop.ErrUnknownTool.Error()) {
		t.Fatalf("tool results = %v", results)
	}
}

func TestWorkspaceMountServesTheStoreReadOnly(t *testing.T) {
	agentDir := t.TempDir()
	prefix := filepath.Join(agentDir, "workflows", "workflow")
	db, err := kv.Open(filepath.Join(agentDir, "store.db"))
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
		{toolloop.ReadFileToolName, fmt.Sprintf(`{"path":%q,"offset":2,"limit":1}`, taskPath)},
		{toolloop.ListToolName, fmt.Sprintf(`{"path":%q}`, filepath.Dir(taskPath))},
		{toolloop.GrepSearchToolName, fmt.Sprintf(`{"pattern":"beta","path":%q}`, filepath.Join(prefix, "runs"))},
		{toolloop.GlobFilesToolName, fmt.Sprintf(`{"pattern":"*.md","path":%q}`, filepath.Join(prefix, "runs", "run-abc123"))},
		{toolloop.EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"alpha","new":"gamma"}`, taskPath)},
		{toolloop.WriteToolName, fmt.Sprintf(`{"path":%q,"content":"gone"}`, taskPath)},
	}
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index < len(steps) {
			return toolReply(indexString(index), steps[index].tool, steps[index].args)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) {
		l.Gate = toolloop.AllowAll
		l.Mount = toolloop.WithMount(prefix, fsys)
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	results := srv.request(len(steps)).toolResults()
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
	client := toolloop.NewWebClient()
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
	client := toolloop.NewWebClient()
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
	client := toolloop.NewWebClient()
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
	client := toolloop.NewWebClient()
	if _, err := client.Search(context.Background(), "   ", 5); !errors.Is(err, toolloop.ErrWebEmptyQuery) {
		t.Fatalf("error = %v, want ErrEmptyQuery", err)
	}
}

func TestSearchNoResults(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><body>nothing here</body></html>`)
	})
	client := toolloop.NewWebClient()
	client.DDGURL = server.URL
	client.Env = func(string) string { return "" }
	if _, err := client.Search(context.Background(), "missing", 5); !errors.Is(err, toolloop.ErrWebNoResults) {
		t.Fatalf("error = %v, want ErrNoResults", err)
	}
}

func TestFetchStatus(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	client := toolloop.NewWebClient()
	if _, err := client.Fetch(context.Background(), server.URL); !errors.Is(err, toolloop.ErrWebStatus) {
		t.Fatalf("error = %v, want ErrStatus", err)
	}
}

func TestFetchScheme(t *testing.T) {
	client := toolloop.NewWebClient()
	if _, err := client.Fetch(context.Background(), "file:///etc/passwd"); !errors.Is(err, toolloop.ErrWebScheme) {
		t.Fatalf("error = %v, want ErrScheme", err)
	}
}

func TestFetchTruncates(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprint(w, "0123456789ABCDEF")
	})
	client := toolloop.NewWebClient()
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
	client := toolloop.NewWebClient()
	if _, err := client.Fetch(ctx, server.URL); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestLoopReportsEachToolCallAndItsFailure(t *testing.T) {
	_, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("call_a", toolloop.ReadFileToolName, `{"path":"missing.txt"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	var events []toolloop.LoopEvent
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.OnEvent = func(event toolloop.LoopEvent) { events = append(events, event) }
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %+v, want the call and its result", events)
	}
	start, result := events[0], events[1]
	if start.Kind != toolloop.LoopToolStart || start.ID != "call_a" || start.Text != `{"path":"missing.txt"}` {
		t.Fatalf("start = %+v", start)
	}
	if result.Kind != toolloop.LoopToolResult || result.ID != "call_a" || !result.Failed || result.Text == "" {
		t.Fatalf("result = %+v, want a failed result for the same call", result)
	}
}
