package webui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const workflowSeedTask = "inspect the workflow store\n\nsecond line"

func stripPathBreaks(body string) string {
	return strings.ReplaceAll(body, "<wbr>", "")
}

func seedWorkflowRun(t *testing.T, dir string) string {
	t.Helper()
	store, err := workflow.Open(dir)
	if err != nil {
		t.Fatalf("workflow.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("workflow store close: %v", err)
		}
	})
	id, root, err := store.CreateRun(workflow.CreateRunOpts{Cwd: dir, Task: workflowSeedTask})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if err := store.WriteFile(filepath.Join(root, "research.md"), []byte("# Findings\nkeep the store read-only\n"), 0o640); err != nil {
		t.Fatalf("write research.md: %v", err)
	}
	if err := store.SaveState(id, workflow.State{Stage: 1, Paused: true, Outcome: workflow.OutcomeAdvance}); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	return id
}

func TestWorkflowStorePages(t *testing.T) {
	s, _, dir := newTestServer(t)
	id := seedWorkflowRun(t, dir)

	list := get(t, s, "/workflow", nil)
	if list.Code != http.StatusOK {
		t.Fatalf("GET /workflow status = %d body = %s", list.Code, list.Body.String())
	}
	listBody := stripPathBreaks(list.Body.String())
	for _, want := range []string{"Workflow Store", id, "inspect the workflow store", "Design", "paused", "outcome: advance", "stages/01_research/CONTEXT.md", "Stage Contracts"} {
		if !strings.Contains(listBody, want) {
			t.Fatalf("workflow list missing %q", want)
		}
	}

	run := get(t, s, "/workflow/runs/"+url.PathEscape(id), nil)
	if run.Code != http.StatusOK {
		t.Fatalf("GET /workflow/runs/{id} status = %d body = %s", run.Code, run.Body.String())
	}
	runBody := stripPathBreaks(run.Body.String())
	for _, want := range []string{id, "runs/" + id + "/task.md", "state.json", "Export", "Design"} {
		if !strings.Contains(runBody, want) {
			t.Fatalf("workflow run page missing %q", want)
		}
	}

	file := get(t, s, "/workflow/file?path="+url.QueryEscape("runs/"+id+"/research.md"), nil)
	if file.Code != http.StatusOK {
		t.Fatalf("GET /workflow/file status = %d body = %s", file.Code, file.Body.String())
	}
	fileBody := stripPathBreaks(file.Body.String())
	for _, want := range []string{"# Findings", "keep the store read-only", "runs/" + id + "/research.md", "-rw-r-----"} {
		if !strings.Contains(fileBody, want) {
			t.Fatalf("workflow file page missing %q", want)
		}
	}

	dirListing := get(t, s, "/workflow/file?path="+url.QueryEscape("runs/"+id), nil)
	if dirListing.Code != http.StatusOK {
		t.Fatalf("GET /workflow/file dir status = %d", dirListing.Code)
	}
	dirBody := dirListing.Body.String()
	for _, want := range []string{"task.md", "research.md", "state.json"} {
		if !strings.Contains(dirBody, want) {
			t.Fatalf("workflow directory page missing %q", want)
		}
	}
}

func TestWorkflowStoreErrors(t *testing.T) {
	s, _, dir := newTestServer(t)
	id := seedWorkflowRun(t, dir)

	if got := get(t, s, "/workflow/file?path="+url.QueryEscape("../../etc/passwd"), nil); got.Code != http.StatusBadRequest {
		t.Fatalf("invalid path status = %d, want 400", got.Code)
	}
	if got := get(t, s, "/workflow/file?path="+url.QueryEscape("runs/"+id+"/missing.md"), nil); got.Code != http.StatusNotFound {
		t.Fatalf("missing file status = %d, want 404", got.Code)
	}
	if got := get(t, s, "/workflow/runs/..%2Fetc", nil); got.Code != http.StatusBadRequest {
		t.Fatalf("invalid run id status = %d, want 400", got.Code)
	}
	if got := get(t, s, "/workflow/runs/run-missing", nil); got.Code != http.StatusNotFound {
		t.Fatalf("missing run status = %d, want 404", got.Code)
	}
}

func TestWorkflowStoreEmptyAgentDir(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.opts.AgentDir = ""
	page := get(t, s, "/workflow", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET /workflow without agent dir status = %d, want 200", page.Code)
	}
	if !strings.Contains(page.Body.String(), "No agent directory is configured") {
		t.Fatalf("workflow page missing empty state: %s", page.Body.String())
	}
}

func TestWorkflowExport(t *testing.T) {
	s, _, dir := newTestServer(t)
	id := seedWorkflowRun(t, dir)

	rec := get(t, s, "/workflow/runs/"+url.PathEscape(id)+"/export", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("export status = %d body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Disposition"); got != "attachment; filename="+id+".tar.gz" {
		t.Fatalf("content disposition = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/gzip" {
		t.Fatalf("content type = %q", got)
	}
	gz, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	entries := map[string]int64{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			t.Fatalf("tar read: %v", err)
		}
		entries[header.Name] = header.Mode
	}
	for _, want := range []string{"runs/" + id + "/task.md", "runs/" + id + "/cwd.txt", "runs/" + id + "/research.md", "runs/" + id + "/state.json"} {
		if _, ok := entries[want]; !ok {
			t.Fatalf("export missing %q in %v", want, entries)
		}
	}
	if got := entries["runs/"+id+"/research.md"]; got != 0o640 {
		t.Fatalf("research.md mode = %o, want 640", got)
	}

	if got := get(t, s, "/workflow/runs/run-missing/export", nil); got.Code != http.StatusNotFound {
		t.Fatalf("missing export status = %d, want 404", got.Code)
	}
}

func TestWorkflowRunIDValidation(t *testing.T) {
	for _, id := range []string{"run-abc123", "custom", "a.b"} {
		if !validWorkflowRunID(id) {
			t.Fatalf("%q should be valid", id)
		}
	}
	for _, id := range []string{"", ".", "..", "../x", "a/b", `a\b`} {
		if validWorkflowRunID(id) {
			t.Fatalf("%q should be invalid", id)
		}
	}
}

func TestWorkflowPrettyJSON(t *testing.T) {
	got, ok := workflowPrettyJSON([]byte(`{"stage":1}`))
	if !ok || !strings.Contains(got, "\n") {
		t.Fatalf("pretty json = %q ok=%v", got, ok)
	}
	got, ok = workflowPrettyJSON([]byte("not json"))
	if !ok || got != "not json" {
		t.Fatalf("raw json = %q ok=%v", got, ok)
	}
	if _, ok := workflowPrettyJSON(nil); ok {
		t.Fatal("empty json should not be ok")
	}
}

func TestWorkflowStoreSessionUpdateIgnored(t *testing.T) {
	rec, ch := startRecord(t, "run-1")
	ch <- core.Event{Type: eventSessionUpdate, Data: map[string]any{"kind": "available_commands_update", "update": json.RawMessage(`{"availableCommands":[]}`)}}
	eventually(t, func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return len(rec.events) == 1
	})
	items, _, _, _ := rec.snapshot(0)
	if len(items) != 0 {
		t.Fatalf("empty session update rendered %d items", len(items))
	}
}
