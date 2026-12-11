package webui

import (
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/vfs"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

func (s *Server) closeWorkflowStore(store workflow.Store) {
	if err := store.Close(); err != nil {
		s.log.Warn("workflow store close", "error", err)
	}
}

func (s *Server) handleWorkflow(w http.ResponseWriter, r *http.Request) {
	page := views.WorkflowPage{Page: s.page("Endmin // Workflow", "workflow"), AgentDir: s.opts.AgentDir}
	store, err := openWorkflowStore(s.opts.AgentDir)
	if err != nil {
		page.Error = workflowStoreMessage(err)
		s.render(w, r, http.StatusOK, views.WorkflowPageView(page))
		return
	}
	defer s.closeWorkflowStore(store)
	runs, err := workflowRuns(store)
	if err != nil {
		page.Error = workflowStoreMessage(err)
	} else {
		page.Runs = runs
		page.HasRuns = len(runs) > 0
	}
	if contracts, contractErr := workflowContracts(store); contractErr != nil {
		s.log.Warn("workflow contracts", "error", contractErr)
	} else {
		page.Contracts = contracts
	}
	s.render(w, r, http.StatusOK, views.WorkflowPageView(page))
}

func (s *Server) handleWorkflowRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validWorkflowRunID(id) {
		s.fail(w, r, http.StatusBadRequest, "Invalid run id")
		return
	}
	page := views.WorkflowRunPage{Page: s.page("Endmin // Workflow", "workflow"), Run: views.WorkflowRun{ID: id}}
	store, err := openWorkflowStore(s.opts.AgentDir)
	if err != nil {
		page.Error = workflowStoreMessage(err)
		s.render(w, r, http.StatusOK, views.WorkflowRunPageView(page))
		return
	}
	defer s.closeWorkflowStore(store)
	info, err := store.FS.Stat("runs/" + id)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.fail(w, r, http.StatusNotFound, "Workflow run not found")
			return
		}
		page.Error = workflowStoreMessage(err)
		s.render(w, r, http.StatusOK, views.WorkflowRunPageView(page))
		return
	}
	if !info.IsDir() {
		s.fail(w, r, http.StatusNotFound, "Workflow run not found")
		return
	}
	entries, err := workflowRunEntries(store, id, true)
	if err != nil {
		page.Error = workflowStoreMessage(err)
		s.render(w, r, http.StatusOK, views.WorkflowRunPageView(page))
		return
	}
	if runs, runErr := workflowRuns(store); runErr == nil {
		for _, run := range runs {
			if run.ID == id {
				page.Run = run
				break
			}
		}
	}
	page.Files = workflowFileViews(entries)
	page.Knowledge = workflowHasKnowledge(entries, id)
	if data, readErr := store.FS.ReadFile("runs/" + id + "/state.json"); readErr == nil {
		page.StateJSON, page.StateOK = workflowPrettyJSON(data)
	}
	s.render(w, r, http.StatusOK, views.WorkflowRunPageView(page))
}

func workflowHasKnowledge(entries []vfs.Entry, id string) bool {
	prefix := "runs/" + id + "/knowledge/"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Path, prefix) {
			return true
		}
	}
	return false
}

func (s *Server) handleWorkflowFile(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("path")
	key, ok := workflowPath(raw)
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "Invalid workflow path")
		return
	}
	page := views.WorkflowFilePage{Page: s.page("Endmin // Workflow", "workflow"), Key: key, Name: views.BaseName(key), Dir: views.DirName(key)}
	page.BackHref, page.BackText = workflowBackLink(key)
	store, err := openWorkflowStore(s.opts.AgentDir)
	if err != nil {
		page.Error = workflowStoreMessage(err)
		s.render(w, r, http.StatusOK, views.WorkflowFilePageView(page))
		return
	}
	defer s.closeWorkflowStore(store)
	info, err := store.FS.Stat(key)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.fail(w, r, http.StatusNotFound, "Workflow file not found")
			return
		}
		page.Error = workflowStoreMessage(err)
		s.render(w, r, http.StatusOK, views.WorkflowFilePageView(page))
		return
	}
	page.Mode = info.Mode().Perm().String()
	page.Size = views.FormatBytes(info.Size())
	if !info.ModTime().IsZero() {
		page.Updated = info.ModTime().Format("2006-01-02 15:04:05")
	}
	if info.IsDir() {
		entries, err := workflowDirectoryEntries(store.FS, key)
		if err != nil {
			page.Error = workflowStoreMessage(err)
			s.render(w, r, http.StatusOK, views.WorkflowFilePageView(page))
			return
		}
		page.IsDir = true
		page.Entries = entries
		s.render(w, r, http.StatusOK, views.WorkflowFilePageView(page))
		return
	}
	data, err := store.FS.ReadFile(key)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.fail(w, r, http.StatusNotFound, "Workflow file not found")
			return
		}
		page.Error = workflowStoreMessage(err)
		s.render(w, r, http.StatusOK, views.WorkflowFilePageView(page))
		return
	}
	if workflowBinary(data) {
		page.Binary = true
	} else {
		page.Content = string(data)
	}
	s.render(w, r, http.StatusOK, views.WorkflowFilePageView(page))
}

func (s *Server) handleWorkflowExport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validWorkflowRunID(id) {
		s.fail(w, r, http.StatusBadRequest, "Invalid run id")
		return
	}
	store, err := openWorkflowStore(s.opts.AgentDir)
	if err != nil {
		s.fail(w, r, http.StatusServiceUnavailable, workflowStoreMessage(err))
		return
	}
	defer s.closeWorkflowStore(store)
	info, err := store.FS.Stat("runs/" + id)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.fail(w, r, http.StatusNotFound, "Workflow run not found")
			return
		}
		s.fail(w, r, http.StatusInternalServerError, workflowStoreMessage(err))
		return
	}
	if !info.IsDir() {
		s.fail(w, r, http.StatusNotFound, "Workflow run not found")
		return
	}
	knowledge := false
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("knowledge"))) {
	case "1", "true", "yes":
		knowledge = true
	}
	entries, err := workflowRunEntries(store, id, knowledge)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, workflowStoreMessage(err))
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": id + ".tar.gz"})
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err := writeWorkflowArchive(w, entries); err != nil {
		s.log.Error("workflow export failed", "run", id, "error", err)
	}
}
