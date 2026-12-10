package engine_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
}

func initGoProject(t *testing.T, root string) {
	t.Helper()
	for name, body := range map[string]string{
		"go.mod":        "module fixmod\n\ngo 1.27\n",
		"retry_test.go": "package retry\n\nimport \"testing\"\n\nfunc TestRetry(t *testing.T) {}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	endmintest.Git(t, root, "add", "-A")
	endmintest.Git(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "go module")
}

func TestWorkflowCheckStoresEvidence(t *testing.T) {
	requireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	id := e.startResearch(startPrompt)
	res, err := e.execute("workflow_check", `{"scope":"all"}`)
	must(t, err)
	if res.IsError || !strings.Contains(res.Text, "evidence: ev-1") {
		t.Fatalf("workflow_check = %+v", res)
	}
	if !slices.Contains(e.eventKinds(), engine.EventCheckStarted) || !slices.Contains(e.eventKinds(), engine.EventCheckFinished) {
		t.Fatalf("events = %v", e.eventKinds())
	}

	listed, err := e.execute("workflow_evidence", `{}`)
	must(t, err)
	if !strings.Contains(listed.Text, "001-baseline") {
		t.Fatalf("evidence list = %q", listed.Text)
	}
	record, err := e.execute("workflow_evidence", `{"id":"ev-1"}`)
	must(t, err)
	if !strings.Contains(record.Text, "# ev-1 baseline") || !strings.Contains(record.Text, "- stage: research") {
		t.Fatalf("evidence = %q", record.Text)
	}
	if !strings.Contains(record.Text, id) {
		t.Fatalf("evidence must name the run: %q", record.Text)
	}

	hits, err := e.execute("workflow_knowledge_search", `{"query":"baseline evidence"}`)
	must(t, err)
	if !strings.Contains(hits.Text, "evidence") {
		t.Fatalf("knowledge search = %q", hits.Text)
	}
}

func TestWorkflowCheckCachesBaseline(t *testing.T) {
	requireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	e.startResearch(startPrompt)
	first, err := e.execute("workflow_check", `{}`)
	must(t, err)
	second, err := e.execute("workflow_check", `{}`)
	must(t, err)
	if !strings.Contains(first.Text, "ev-1") || !strings.Contains(second.Text, "ev-2") {
		t.Fatalf("first = %q second = %q", first.Text, second.Text)
	}
	if !strings.Contains(second.Text, "checks=3") || !strings.Contains(second.Text, "failed=0") {
		t.Fatalf("second = %q", second.Text)
	}
}

func TestWorkflowCheckBaselineKeyedByCommands(t *testing.T) {
	requireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	e.startResearch(startPrompt)
	narrow, err := e.execute("workflow_check", `{"checks":["go-vet"]}`)
	must(t, err)
	if !strings.Contains(narrow.Text, "checks=1") {
		t.Fatalf("narrow = %q", narrow.Text)
	}
	full, err := e.execute("workflow_check", `{"scope":"all"}`)
	must(t, err)
	if !strings.Contains(full.Text, "checks=3") {
		t.Fatalf("a narrowed baseline must not be reused for a full run: %q", full.Text)
	}
}

func TestWorkflowCheckStoresCoverage(t *testing.T) {
	requireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	res, err := e.execute("workflow_check", `{"scope":"all","coverage":true}`)
	must(t, err)
	if res.IsError || !strings.Contains(res.Text, "- coverage: covered=") {
		t.Fatalf("workflow_check coverage = %+v", res)
	}
}

func TestWorkflowCheckRejectsProjectChecksOutsideExecute(t *testing.T) {
	requireGit(t)
	e := newEnv(t)
	if err := os.MkdirAll(filepath.Join(e.project, ".endmin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.project, ".endmin", "checks.json"), []byte(`[{"name":"noop","argv":["true"],"kind":"build"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.startResearch(startPrompt)
	res, err := e.execute("workflow_check", `{}`)
	must(t, err)
	if res.Text != engine.ErrProjectChecksDenied {
		t.Fatalf("workflow_check = %q", res.Text)
	}
}

func TestWorkflowCheckRejectsInvalidOverride(t *testing.T) {
	requireGit(t)
	e := newEnv(t)
	if err := os.MkdirAll(filepath.Join(e.project, ".endmin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.project, ".endmin", "checks.json"), []byte(`[{"name":"noop","argv":[]}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.startResearch(startPrompt)
	res, err := e.execute("workflow_check", `{}`)
	must(t, err)
	if !strings.Contains(res.Text, "invalid project check override") {
		t.Fatalf("workflow_check = %q", res.Text)
	}
}

func TestWorkflowCheckRequiresStage(t *testing.T) {
	e := newBareEnv(t)
	_, err := e.execute("workflow_check", `{}`)
	expectError(t, err, engine.ErrNoActiveStage)
	_, err = e.execute("workflow_evidence", `{}`)
	expectError(t, err, engine.ErrNoActiveStage)
	_, err = e.execute("workflow_check", `{"scope":"everything"}`)
	expectError(t, err, engine.ErrCheckScope)
}
