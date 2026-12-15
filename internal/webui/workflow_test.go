package webui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestWorkflowRunFilesListsKnowledgeWithoutContent(t *testing.T) {
	_, _, dir := newTestServer(t)
	store, err := workflow.Open(dir)
	if err != nil {
		t.Fatalf("workflow.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("workflow store close: %v", err)
		}
	})
	id, root, err := store.CreateRun(workflow.CreateRunOpts{Cwd: dir, Task: "list knowledge"})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	body := "# Knowledge\nentity body\n"
	if err := store.WriteFile(filepath.Join(root, "knowledge", "entities", "retry.md"), []byte(body), 0o640); err != nil {
		t.Fatalf("write knowledge: %v", err)
	}

	files, err := workflowRunFiles(store, id, true)
	if err != nil {
		t.Fatalf("workflowRunFiles: %v", err)
	}
	want := "runs/" + id + "/knowledge/entities/retry.md"
	found := false
	for _, file := range files {
		if file.Key != want {
			continue
		}
		found = true
		if file.Size != int64(len(body)) {
			t.Fatalf("knowledge size = %d, want %d", file.Size, len(body))
		}
		if file.Mode == "" {
			t.Fatal("knowledge mode is empty")
		}
	}
	if !found {
		t.Fatalf("workflowRunFiles missing %q in %+v", want, files)
	}

	entries, err := workflowRunEntries(store, id, true)
	if err != nil {
		t.Fatalf("workflowRunEntries: %v", err)
	}
	for _, entry := range entries {
		if entry.Path == want && string(entry.Data) != body {
			t.Fatalf("export entry lost content: %q", string(entry.Data))
		}
	}
}

func postForm(t *testing.T, s *Server, target string, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	return recorder
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func TestDirBrowserListsOnlyFolders(t *testing.T) {
	s, _, _ := newTestServer(t)
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "alpha"))
	mustMkdir(t, filepath.Join(root, "Beta"))
	mustMkdir(t, filepath.Join(root, ".secret"))
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	page := get(t, s, "/fs/dirs?path="+url.QueryEscape(root)+"&target=cwd", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET /fs/dirs status = %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{"alpha", "Beta", "2 folders", "Show hidden (1)", `data-dir-target="cwd"`, "Use this folder"} {
		if !strings.Contains(body, want) {
			t.Fatalf("browser body missing %q", want)
		}
	}
	for _, unwanted := range []string{"notes.txt", ".secret"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("browser body should hide %q", unwanted)
		}
	}

	hidden := get(t, s, "/fs/dirs?path="+url.QueryEscape(root)+"&target=add_dirs&hidden=1", nil)
	if hidden.Code != http.StatusOK {
		t.Fatalf("GET /fs/dirs hidden status = %d", hidden.Code)
	}
	hiddenBody := hidden.Body.String()
	for _, want := range []string{".secret", `data-dir-target="add_dirs"`, "Add this folder", "3 folders"} {
		if !strings.Contains(hiddenBody, want) {
			t.Fatalf("hidden browser body missing %q", want)
		}
	}

	missingPath := filepath.Join(root, "does-not-exist")
	missing := get(t, s, "/fs/dirs?path="+url.QueryEscape(missingPath), nil)
	if missing.Code != http.StatusOK {
		t.Fatalf("missing path status = %d", missing.Code)
	}
	if !strings.Contains(missing.Body.String(), "does not exist") {
		t.Fatal("missing path should render an inline error")
	}
}

func TestDirBrowserMkdir(t *testing.T) {
	s, _, _ := newTestServer(t)
	root := t.TempDir()

	created := postForm(t, s, "/fs/mkdir", url.Values{
		"path":   {root},
		"name":   {"browse-test"},
		"target": {"cwd"},
	})
	if created.Code != http.StatusOK {
		t.Fatalf("POST /fs/mkdir status = %d", created.Code)
	}
	newPath := filepath.Join(root, "browse-test")
	if info, err := os.Stat(newPath); err != nil || !info.IsDir() {
		t.Fatalf("folder was not created: %v", err)
	}
	if !strings.Contains(created.Body.String(), newPath) {
		t.Fatalf("mkdir response missing new path %q", newPath)
	}

	existing := postForm(t, s, "/fs/mkdir", url.Values{
		"path": {root},
		"name": {"browse-test"},
	})
	if existing.Code != http.StatusOK || !strings.Contains(existing.Body.String(), "already exists") {
		t.Fatalf("existing folder = %d %q", existing.Code, existing.Body.String())
	}

	cases := []struct {
		name string
		want string
	}{
		{"../x", "cannot contain slashes"},
		{"a/b", "cannot contain slashes"},
		{"", "required"},
		{"..", "cannot be . or .."},
	}
	for _, tc := range cases {
		reply := postForm(t, s, "/fs/mkdir", url.Values{"path": {root}, "name": {tc.name}})
		if reply.Code != http.StatusOK {
			t.Fatalf("mkdir %q status = %d", tc.name, reply.Code)
		}
		if !strings.Contains(reply.Body.String(), tc.want) {
			t.Fatalf("mkdir %q body missing %q: %q", tc.name, tc.want, reply.Body.String())
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "x")); err == nil {
		t.Fatal("../x must not create a folder outside the parent")
	}
	if _, err := os.Stat(filepath.Join(root, "a")); err == nil {
		t.Fatal("a/b must not create a folder")
	}
}

func TestDirBrowserRejectsCrossSiteMkdir(t *testing.T) {
	s, _, _ := newTestServer(t)
	root := t.TempDir()
	req := httptest.NewRequest(http.MethodPost, "/fs/mkdir", strings.NewReader(url.Values{
		"path": {root},
		"name": {"cross-site"},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("cross-site mkdir status = %d, want 403", recorder.Code)
	}
	if _, err := os.Stat(filepath.Join(root, "cross-site")); err == nil {
		t.Fatal("cross-site mkdir must not create a folder")
	}
}
