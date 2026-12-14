package engine_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/knowledge"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type failingIndexer struct{}

func (failingIndexer) Index(context.Context, string, string, []knowledge.Doc) (knowledge.Stats, error) {
	return knowledge.Stats{}, errors.New("indexer down")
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
	e.engine = engine.New(e.fake, e.runner, llm.DefaultDoer(), engine.Config{
		AgentDir: e.agentDir,
		Models:   endmintest.TestPrefs(),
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
	if !slices.Contains(kinds(), engine.EventKnowledgeIndexed) {
		t.Fatalf("events = %v, want %s", kinds(), engine.EventKnowledgeIndexed)
	}
	runDir := e.store.RunDir(id)
	indexPath := filepath.Join(runDir, "knowledge", "index.md")
	res, err = e.execute(engine.ToolWorkflowRead, fmt.Sprintf(`{"path":%q}`, indexPath))
	must(t, err)
	if !strings.Contains(res.Text, "file:retry.go") {
		t.Fatalf("knowledge index = %q", res.Text)
	}
	res, err = e.execute(engine.ToolWorkflowLs, fmt.Sprintf(`{"path":%q}`, filepath.Join(runDir, "knowledge")))
	must(t, err)
	for _, want := range []string{"index.md", "entities/", "chunks/"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("workflow_ls knowledge = %q, want %q", res.Text, want)
		}
	}
	res, err = e.execute(engine.ToolWorkflowKnowledgeSearch, `{"query":"quantum flux capacitor"}`)
	must(t, err)
	if !strings.Contains(res.Text, "quantum flux capacitor") || !strings.Contains(filepath.ToSlash(res.Text), "knowledge/chunks/") {
		t.Fatalf("knowledge search = %q", res.Text)
	}
	res, err = e.execute(engine.ToolWorkflowKnowledgeSearch, `{"query":"quantum flux capacitor","scope":"project","k":3}`)
	must(t, err)
	if !strings.Contains(res.Text, "quantum flux capacitor") {
		t.Fatalf("project knowledge search = %q", res.Text)
	}
	if _, err := e.execute(engine.ToolWorkflowKnowledgeSearch, `{"query":"","scope":"run"}`); err == nil || err.Error() != engine.ErrKnowledgeQuery {
		t.Fatalf("empty query error = %v", err)
	}
	if _, err := e.execute(engine.ToolWorkflowKnowledgeSearch, `{"query":"x","scope":"galaxy"}`); err == nil || err.Error() != engine.ErrKnowledgeScope {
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
	indexer := knowledge.NewIndexer(e.store.DB())
	ctx := context.Background()
	own := []knowledge.Doc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- retry.go:4 drives the scheduler loop.\n"}}
	other := []knowledge.Doc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- the quantum flux capacitor lives in another run.\n"}}
	if _, err := indexer.Index(ctx, id, e.project, own); err != nil {
		t.Fatalf("index own run: %v", err)
	}
	if _, err := indexer.Index(ctx, "run-other1", e.project, other); err != nil {
		t.Fatalf("index other run: %v", err)
	}
	res, err := e.execute(engine.ToolWorkflowKnowledgeSearch, `{"query":"quantum flux capacitor","scope":"project","k":5}`)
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
	indexer := knowledge.NewIndexer(e.store.DB())
	ctx := context.Background()
	own := []knowledge.Doc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- retry.go:40 gates retries with the quantum flux capacitor.\n\n## Open questions\n\n- none\n"}}
	if _, err := indexer.Index(ctx, id, e.project, own); err != nil {
		t.Fatalf("index own run: %v", err)
	}
	res, err := e.execute(engine.ToolWorkflowKnowledgeSearch, `{"query":"quantum flux capacitor","scope":"run","k":3}`)
	must(t, err)
	paths := knowledgePaths(res.Text)
	if len(paths) == 0 {
		t.Fatalf("same-run search = %q, want a readable chunk path", res.Text)
	}
	for _, path := range paths {
		read, err := e.execute(engine.ToolWorkflowRead, fmt.Sprintf(`{"path":%q}`, path))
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
	e.engine = engine.New(e.fake, e.runner, llm.DefaultDoer(), engine.Config{
		AgentDir:  e.agentDir,
		Models:    endmintest.TestPrefs(),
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
	if !slices.Contains(got, engine.EventKnowledgeFailed) || !slices.Contains(got, engine.EventOutputAccepted) {
		t.Fatalf("events = %v, want %s and %s", got, engine.EventKnowledgeFailed, engine.EventOutputAccepted)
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
