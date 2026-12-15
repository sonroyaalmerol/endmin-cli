package endmin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestCodeToolsDuringResearch(t *testing.T) {
	e := newEnv(t)
	must(t, os.WriteFile(filepath.Join(e.project, "go.mod"), []byte("module retrymod\n\ngo 1.22\n"), 0o600))
	source := "package retry\n\nfunc Retry(n int) int { return backoff(n) }\n\nfunc backoff(n int) int { return n }\n"
	must(t, os.WriteFile(filepath.Join(e.project, "retry.go"), []byte(source), 0o600))
	e.fake.SetAllTools(append(e.fake.All(), endmin.ToolGetSymbols, endmin.ToolCodeSymbols, endmin.ToolCodeDefinition, endmin.ToolCodeCallers, endmin.ToolCodeCallees, endmin.ToolCodeImpact))
	e.startResearch("Map the retry pipeline.")

	for _, name := range []string{endmin.ToolGetSymbols, endmin.ToolCodeSymbols, endmin.ToolCodeDefinition, endmin.ToolCodeCallers, endmin.ToolCodeCallees, endmin.ToolCodeImpact} {
		if !slices.Contains(e.activeTools(), name) {
			t.Fatalf("active tools %v lack %q", e.activeTools(), name)
		}
	}

	res, err := e.execute("get_symbols", `{"path":"retry.go"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry.go") || !strings.Contains(res.Text, "func Retry") || !strings.Contains(res.Text, "symbols shown") {
		t.Fatalf("get_symbols = %q", res.Text)
	}

	res, err = e.execute("code_symbols", `{"query":"Retry"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry.go:") || !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_symbols = %q", res.Text)
	}

	res, err = e.execute("code_definition", `{"symbol":"retrymod.backoff"}`)
	must(t, err)
	if !strings.Contains(res.Text, "retry.go:5") {
		t.Fatalf("code_definition = %q", res.Text)
	}

	res, err = e.execute("code_callers", `{"symbol":"backoff"}`)
	must(t, err)
	if !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_callers = %q", res.Text)
	}

	res, err = e.execute("code_callees", `{"symbol":"Retry","depth":2}`)
	must(t, err)
	if !strings.Contains(res.Text, ".backoff") {
		t.Fatalf("code_callees = %q", res.Text)
	}

	res, err = e.execute("code_impact", `{"symbols":["retrymod.backoff"]}`)
	must(t, err)
	if !strings.Contains(res.Text, "affected decls=") || !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_impact = %q", res.Text)
	}

	res, err = e.execute("code_impact", `{"diff":true}`)
	must(t, err)
	if !strings.Contains(res.Text, "affected decls=") || !strings.Contains(res.Text, ".Retry") {
		t.Fatalf("code_impact diff = %q", res.Text)
	}

	if _, err := e.execute("code_symbols", `{}`); err == nil {
		t.Fatal("code_symbols accepted an empty query")
	}
	if _, err := e.execute("code_impact", `{}`); err == nil {
		t.Fatal("code_impact accepted no target")
	}
}

const getSymbolsSource = `package pkg

type Alpha struct{}

func (Alpha) Apply() int { return 1 }

type Beta struct{}

func Run(n int) int { return helper(n) }

func helper(n int) int { return n + 1 }
`

func getSymbolsRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	repo := workerInitRepo(t)
	write(t, filepath.Join(repo, "go.mod"), "module sample\n\ngo 1.22\n")
	write(t, filepath.Join(repo, "pkg", "a.go"), getSymbolsSource)
	write(t, filepath.Join(repo, "pkg2", "b.go"), "package pkg2\n\nfunc Other() int { return 2 }\n")
	write(t, filepath.Join(repo, "notes.txt"), "not source\n")
	commitAll(t, repo)
	return repo
}

func callGetSymbols(t *testing.T, repo, args string) (string, error) {
	t.Helper()
	return endmin.GetSymbols(context.Background(), repo, workflow.CodeGraphOptions{}, json.RawMessage(args))
}

func TestGetSymbolsFile(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"pkg/a.go"}`)
	workerMust(t, err)
	for _, want := range []string{"pkg/a.go", "type Alpha", "method Alpha.Apply", "func Run", "func helper", "[5 of 5 symbols shown]"} {
		if !strings.Contains(text, want) {
			t.Fatalf("get_symbols missing %q: %q", want, text)
		}
	}
	if strings.Index(text, "type Alpha") > strings.Index(text, "method Alpha.Apply") {
		t.Fatalf("get_symbols is not ordered by line: %q", text)
	}
}

func TestGetSymbolsKinds(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["type"]}`)
	workerMust(t, err)
	if !strings.Contains(text, "type Alpha") || !strings.Contains(text, "type Beta") || strings.Contains(text, "func Run") {
		t.Fatalf("kinds filter = %q", text)
	}
	if !strings.HasSuffix(text, "[2 of 2 symbols shown]") {
		t.Fatalf("kinds footer = %q", text)
	}
	text, err = callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["method"]}`)
	workerMust(t, err)
	if !strings.Contains(text, "method Alpha.Apply") || strings.Contains(text, "type Alpha") {
		t.Fatalf("method filter = %q", text)
	}
}

func TestGetSymbolsQuery(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","query":"HELP"}`)
	workerMust(t, err)
	if !strings.Contains(text, "func helper") || strings.Contains(text, "func Run") {
		t.Fatalf("query filter = %q", text)
	}
	if !strings.HasSuffix(text, "[1 of 1 symbols shown]") {
		t.Fatalf("query footer = %q", text)
	}
}

func TestGetSymbolsLimit(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","limit":2}`)
	workerMust(t, err)
	if !strings.Contains(text, "type Alpha") || !strings.Contains(text, "method Alpha.Apply") || strings.Contains(text, "type Beta") {
		t.Fatalf("limit output = %q", text)
	}
	if !strings.HasSuffix(text, "[2 of 5 symbols shown]") {
		t.Fatalf("limit footer = %q", text)
	}
}

func TestGetSymbolsDirectory(t *testing.T) {
	repo := getSymbolsRepo(t)
	text, err := callGetSymbols(t, repo, `{"path":"."}`)
	workerMust(t, err)
	pkg := strings.Index(text, "pkg/a.go")
	pkg2 := strings.Index(text, "pkg2/b.go")
	if pkg < 0 || pkg2 < 0 || pkg > pkg2 {
		t.Fatalf("directory grouping = %q", text)
	}
	if !strings.HasSuffix(text, "[6 of 6 symbols shown]") {
		t.Fatalf("directory footer = %q", text)
	}
	text, err = callGetSymbols(t, repo, `{"path":"pkg","query":"apply"}`)
	workerMust(t, err)
	if !strings.Contains(text, "method Alpha.Apply") || !strings.HasSuffix(text, "[1 of 1 symbols shown]") {
		t.Fatalf("directory filter = %q", text)
	}
}

func TestGetSymbolsRejects(t *testing.T) {
	repo := getSymbolsRepo(t)
	if _, err := callGetSymbols(t, repo, `{}`); err == nil || err.Error() != endmin.ErrGetSymbolsPath {
		t.Fatalf("empty path = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"notes.txt"}`); err == nil || err.Error() != "not an indexed source file: notes.txt" {
		t.Fatalf("non-indexed file = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"../x"}`); err == nil || err.Error() != endmin.ErrGetSymbolsEscape {
		t.Fatalf("parent escape = %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside.go")
	workerMust(t, os.WriteFile(outside, []byte("package outside\n"), 0o600))
	link := filepath.Join(repo, "link.go")
	if err := os.Symlink(outside, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"link.go"}`); err == nil || err.Error() != endmin.ErrGetSymbolsEscape {
		t.Fatalf("symlink escape = %v", err)
	}
	dirLink := filepath.Join(repo, "outdir")
	if err := os.Symlink(filepath.Dir(outside), dirLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"outdir/outside.go"}`); err == nil || err.Error() != endmin.ErrGetSymbolsEscape {
		t.Fatalf("symlink dir escape = %v", err)
	}
}

func TestGetSymbolsValidatesArguments(t *testing.T) {
	repo := getSymbolsRepo(t)
	if _, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","bogus":1}`); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("unknown field = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["var"]}`); err == nil || !strings.Contains(err.Error(), endmin.ErrGetSymbolsKinds) || !strings.Contains(err.Error(), "var") {
		t.Fatalf("unknown kind = %v", err)
	}
	if _, err := callGetSymbols(t, repo, `{"path":"pkg/a.go","kinds":["func","type"],"limit":1}`); err != nil {
		t.Fatalf("valid kinds = %v", err)
	}
}

type failingIndexer struct{}

func (failingIndexer) Index(context.Context, string, string, []workflow.KnowledgeDoc) (workflow.KnowledgeStats, error) {
	return workflow.KnowledgeStats{}, errors.New("indexer down")
}

func knowledgeEvents(t *testing.T) (func(string, any), func() []string) {
	t.Helper()
	var mu sync.Mutex
	var kinds []string
	sink := func(kind string, _ any) {
		mu.Lock()
		kinds = append(kinds, kind)
		mu.Unlock()
	}
	return sink, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(kinds)
	}
}

func TestKnowledgeMapFollowsResearchHandoff(t *testing.T) {
	e := newEnv(t)
	sink, kinds := knowledgeEvents(t)
	e.engine = endmin.New(e.fake, e.runner, llm.DefaultDoer(), endmin.Config{
		AgentDir: e.agentDir,
		Models:   testkit.TestPrefs(),
		Events:   sink,
	})
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	markdown := "## Findings\nretry.go:4 shows the retry loop in Scheduler.Run.\n\n" +
		"## Evidence\n- retry.go:40 gates retries with the quantum flux capacitor.\n\n" +
		"## Open questions\nnone\n"
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"advance"}`, markdown))
	must(t, err)
	if res.IsError {
		t.Fatalf("handoff = %+v", res)
	}
	if !slices.Contains(kinds(), endmin.EventKnowledgeIndexed) {
		t.Fatalf("events = %v, want %s", kinds(), endmin.EventKnowledgeIndexed)
	}
	runDir := e.store.RunDir(id)
	indexPath := filepath.Join(runDir, "knowledge", "index.md")
	res, err = e.execute(endmin.ToolWorkflowRead, fmt.Sprintf(`{"path":%q}`, indexPath))
	must(t, err)
	if !strings.Contains(res.Text, "file:retry.go") {
		t.Fatalf("knowledge index = %q", res.Text)
	}
	res, err = e.execute(endmin.ToolWorkflowLs, fmt.Sprintf(`{"path":%q}`, filepath.Join(runDir, "knowledge")))
	must(t, err)
	for _, want := range []string{"index.md", "entities/", "chunks/"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("workflow_ls knowledge = %q, want %q", res.Text, want)
		}
	}
	res, err = e.execute(endmin.ToolWorkflowKnowledgeSearch, `{"query":"quantum flux capacitor"}`)
	must(t, err)
	if !strings.Contains(res.Text, "quantum flux capacitor") || !strings.Contains(filepath.ToSlash(res.Text), "knowledge/chunks/") {
		t.Fatalf("knowledge search = %q", res.Text)
	}
	res, err = e.execute(endmin.ToolWorkflowKnowledgeSearch, `{"query":"quantum flux capacitor","scope":"project","k":3}`)
	must(t, err)
	if !strings.Contains(res.Text, "quantum flux capacitor") {
		t.Fatalf("project knowledge search = %q", res.Text)
	}
	if _, err := e.execute(endmin.ToolWorkflowKnowledgeSearch, `{"query":"","scope":"run"}`); err == nil || err.Error() != endmin.ErrKnowledgeQuery {
		t.Fatalf("empty query error = %v", err)
	}
	if _, err := e.execute(endmin.ToolWorkflowKnowledgeSearch, `{"query":"x","scope":"galaxy"}`); err == nil || err.Error() != endmin.ErrKnowledgeScope {
		t.Fatalf("bad scope error = %v", err)
	}
	e.nextAuto()
	e.beginStage()
	kickoff := e.lastMessage().Text
	if !strings.Contains(kickoff, fmt.Sprintf(workflow.KickoffKnowledgeFmt, indexPath)) {
		t.Fatalf("design kickoff = %q, want the knowledge sentence", kickoff)
	}
	if !strings.Contains(kickoff, "workflow_knowledge_search") {
		t.Fatalf("design kickoff = %q, want the search tool", kickoff)
	}
}

func TestKnowledgeSearchDropsOtherRunPaths(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	indexer := workflow.NewKnowledgeIndexer(e.store.DB())
	ctx := context.Background()
	own := []workflow.KnowledgeDoc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- retry.go:4 drives the scheduler loop.\n"}}
	other := []workflow.KnowledgeDoc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- the quantum flux capacitor lives in another run.\n"}}
	if _, err := indexer.Index(ctx, id, e.project, own); err != nil {
		t.Fatalf("index own run: %v", err)
	}
	if _, err := indexer.Index(ctx, "run-other1", e.project, other); err != nil {
		t.Fatalf("index other run: %v", err)
	}
	res, err := e.execute(endmin.ToolWorkflowKnowledgeSearch, `{"query":"quantum flux capacitor","scope":"project","k":5}`)
	must(t, err)
	if !strings.Contains(res.Text, "run=run-other1") || !strings.Contains(res.Text, "snippet only") {
		t.Fatalf("other-run hit = %q, want the run id and a snippet-only label", res.Text)
	}
	if !strings.Contains(res.Text, "quantum flux capacitor") {
		t.Fatalf("other-run hit = %q, want the chunk text", res.Text)
	}
	if strings.Contains(res.Text, e.store.RunDir("run-other1")) || strings.Contains(filepath.ToSlash(res.Text), "/knowledge/chunks/") {
		t.Fatalf("other-run hit leaked an unreadable path: %q", res.Text)
	}
}

func TestKnowledgeSearchSameRunPathsReadable(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	indexer := workflow.NewKnowledgeIndexer(e.store.DB())
	ctx := context.Background()
	own := []workflow.KnowledgeDoc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- retry.go:40 gates retries with the quantum flux capacitor.\n\n## Open questions\n\n- none\n"}}
	if _, err := indexer.Index(ctx, id, e.project, own); err != nil {
		t.Fatalf("index own run: %v", err)
	}
	res, err := e.execute(endmin.ToolWorkflowKnowledgeSearch, `{"query":"quantum flux capacitor","scope":"run","k":3}`)
	must(t, err)
	paths := knowledgePaths(res.Text)
	if len(paths) == 0 {
		t.Fatalf("same-run search = %q, want a readable chunk path", res.Text)
	}
	for _, path := range paths {
		read, err := e.execute(endmin.ToolWorkflowRead, fmt.Sprintf(`{"path":%q}`, path))
		must(t, err)
		if !strings.Contains(read.Text, "quantum flux capacitor") {
			t.Fatalf("workflow_read(%s) = %q, want the chunk text", path, read.Text)
		}
	}
}

func knowledgePaths(text string) []string {
	var paths []string
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && strings.Contains(filepath.ToSlash(fields[0]), "/knowledge/chunks/") {
			paths = append(paths, fields[0])
		}
	}
	return paths
}

func TestKnowledgeFailureKeepsHandoff(t *testing.T) {
	e := newEnv(t)
	sink, kinds := knowledgeEvents(t)
	e.engine = endmin.New(e.fake, e.runner, llm.DefaultDoer(), endmin.Config{
		AgentDir:  e.agentDir,
		Models:    testkit.TestPrefs(),
		Events:    sink,
		Knowledge: failingIndexer{},
	})
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	res := e.handoff("# Findings", "advance")
	if res.IsError || !res.Terminate {
		t.Fatalf("handoff = %+v", res)
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeAdvance {
		t.Fatalf("state after failed indexing = %+v", st)
	}
	got := kinds()
	if !slices.Contains(got, endmin.EventKnowledgeFailed) || !slices.Contains(got, endmin.EventOutputAccepted) {
		t.Fatalf("events = %v, want %s and %s", got, endmin.EventKnowledgeFailed, endmin.EventOutputAccepted)
	}
	indexPath := filepath.Join(e.store.RunDir(id), "knowledge", "index.md")
	if _, err := e.store.Stat(indexPath); err == nil {
		t.Fatalf("knowledge index exists after a failed index")
	}
	e.nextAuto()
	e.beginStage()
	if strings.Contains(e.lastMessage().Text, "workflow_knowledge_search") {
		t.Fatalf("kickoff mentions the knowledge map without an index: %q", e.lastMessage().Text)
	}
}

func TestGetSymbolsHiddenPaths(t *testing.T) {
	repo := getSymbolsRepo(t)
	write(t, filepath.Join(repo, "sub", ".hidden", "x.go"), "package hidden\n\nfunc Hidden() int { return 1 }\n")
	for _, path := range []string{".git/HEAD", ".git/nonexistent", "sub/.hidden", "sub/.hidden/x.go"} {
		_, err := callGetSymbols(t, repo, fmt.Sprintf(`{"path":%q}`, path))
		if err == nil || err.Error() != endmin.ErrGetSymbolsHidden {
			t.Fatalf("path %q err = %v", path, err)
		}
	}
	text, err := callGetSymbols(t, repo, `{"path":"."}`)
	workerMust(t, err)
	if !strings.Contains(text, "pkg/a.go") {
		t.Fatalf("outline = %q", text)
	}
}
