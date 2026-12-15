package webui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

var errWorkflowNoAgentDir = errors.New("no agent directory configured")

type workflowRunAggregate struct {
	run   views.WorkflowRun
	mtime time.Time
}

func openWorkflowStore(agentDir string) (workflow.Store, error) {
	dir := strings.TrimSpace(agentDir)
	if dir == "" {
		return workflow.Store{}, errWorkflowNoAgentDir
	}
	return workflow.Open(dir)
}

func workflowStoreMessage(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, errWorkflowNoAgentDir) {
		return "No agent directory is configured, so the workflow store is unavailable."
	}
	return "Workflow store unavailable: " + err.Error()
}

func workflowRuns(store workflow.Store) ([]views.WorkflowRun, error) {
	entries, err := store.FS.Stored("runs")
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*workflowRunAggregate)
	for _, entry := range entries {
		rest, ok := strings.CutPrefix(entry.Path, "runs/")
		if !ok {
			continue
		}
		id, rel, _ := strings.Cut(rest, "/")
		if id == "" {
			continue
		}
		agg := byID[id]
		if agg == nil {
			agg = &workflowRunAggregate{run: views.WorkflowRun{ID: id}}
			byID[id] = agg
		}
		agg.run.Files++
		if entry.MTime.After(agg.mtime) {
			agg.mtime = entry.MTime
		}
		if rel == "task.md" && agg.run.Task == "" {
			agg.run.Task = views.Truncate(views.FirstLine(string(entry.Data)), 120)
		}
	}
	runs := make([]views.WorkflowRun, 0, len(byID))
	for _, agg := range byID {
		if !agg.mtime.IsZero() {
			agg.run.Updated = agg.mtime.Format("2006-01-02 15:04:05")
		}
		if state, stateErr := store.ReadState(agg.run.ID); stateErr == nil {
			agg.run.HasState = true
			agg.run.Completed = state.Completed
			agg.run.Paused = state.Paused
			agg.run.Cancelled = state.Cancelled
			agg.run.Outcome = string(state.Outcome)
			agg.run.Stage = workflowStageLabel(state.Stage)
			agg.run.Flags = workflowStateFlags(state)
		}
		runs = append(runs, agg.run)
	}
	sort.Slice(runs, func(i, j int) bool {
		left, right := byID[runs[i].ID], byID[runs[j].ID]
		if !left.mtime.Equal(right.mtime) {
			return left.mtime.After(right.mtime)
		}
		return runs[i].ID < runs[j].ID
	})
	return runs, nil
}

func workflowStageLabel(stage int) string {
	if stage < 0 || stage >= len(workflow.Stages) {
		return ""
	}
	return workflow.Stages[stage].Label
}

func workflowStateFlags(state workflow.State) []string {
	var flags []string
	if state.Completed {
		flags = append(flags, "completed")
	}
	if state.Paused {
		flags = append(flags, "paused")
	}
	if state.Cancelled {
		flags = append(flags, "cancelled")
	}
	if state.Outcome != "" {
		flags = append(flags, "outcome: "+string(state.Outcome))
	}
	return flags
}

func workflowContracts(store workflow.Store) ([]views.WorkflowFile, error) {
	entries, err := store.FS.Walk("stages")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return workflowFileViews(entries), nil
}

func workflowRunEntries(store workflow.Store, id string, knowledge bool) ([]workflow.VFSEntry, error) {
	entries, err := store.FS.Stored("runs/" + id)
	if err != nil {
		return nil, err
	}
	if !knowledge {
		return entries, nil
	}
	synth, err := store.FS.Walk("runs/" + id + "/knowledge")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return entries, nil
		}
		return nil, err
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		seen[entry.Path] = true
	}
	for _, entry := range synth {
		if seen[entry.Path] {
			continue
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

func workflowRunFiles(store workflow.Store, id string, knowledge bool) ([]views.WorkflowFile, error) {
	stored, err := store.FS.Stored("runs/" + id)
	if err != nil {
		return nil, err
	}
	files := workflowFileViews(stored)
	if !knowledge {
		return files, nil
	}
	synth, err := walkWorkflowStat(store.FS, "runs/"+id+"/knowledge")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return files, nil
		}
		return nil, err
	}
	seen := make(map[string]bool, len(files))
	for _, file := range files {
		seen[file.Key] = true
	}
	for _, file := range synth {
		if seen[file.Key] {
			continue
		}
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Key < files[j].Key })
	return files, nil
}

func walkWorkflowStat(fsys *workflow.VFS, root string) ([]views.WorkflowFile, error) {
	info, err := fsys.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []views.WorkflowFile{workflowFileView(root, info.Size(), info.Mode(), info.ModTime())}, nil
	}
	out := []views.WorkflowFile{}
	var walk func(string) error
	walk = func(dir string) error {
		entries, err := fsys.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			child := path.Join(dir, entry.Name())
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			out = append(out, workflowFileView(child, info.Size(), info.Mode(), info.ModTime()))
		}
		return nil
	}
	if err := walk(root); err != nil {
		return nil, err
	}
	return out, nil
}

func workflowFileViews(entries []workflow.VFSEntry) []views.WorkflowFile {
	out := make([]views.WorkflowFile, 0, len(entries))
	for _, entry := range entries {
		out = append(out, workflowFileView(entry.Path, int64(len(entry.Data)), entry.Mode, entry.MTime))
	}
	return out
}

func workflowFileView(key string, size int64, mode fs.FileMode, mtime time.Time) views.WorkflowFile {
	file := views.WorkflowFile{Key: key, Name: path.Base(key), Size: size, Mode: mode.Perm().String()}
	if dir := path.Dir(key); dir != "." {
		file.Dir = dir
	}
	if !mtime.IsZero() {
		file.Updated = mtime.Format("2006-01-02 15:04:05")
	}
	return file
}

func validWorkflowRunID(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || id == "." || id == ".." {
		return false
	}
	if strings.ContainsAny(id, `/\`) {
		return false
	}
	return fs.ValidPath(id)
}

func workflowPath(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	cleaned := path.Clean(trimmed)
	if cleaned == ".." || cleaned == "." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	if !fs.ValidPath(cleaned) {
		return "", false
	}
	return cleaned, true
}

func workflowRunFromKey(key string) string {
	rest, ok := strings.CutPrefix(key, "runs/")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	if !validWorkflowRunID(id) {
		return ""
	}
	return id
}

func workflowBackLink(key string) (string, string) {
	if id := workflowRunFromKey(key); id != "" {
		return "/workflow/runs/" + id, "Run " + id
	}
	if strings.HasPrefix(key, "stages/") {
		return "/workflow", "Stage contracts"
	}
	return "/workflow", "Workflow store"
}

func workflowPrettyJSON(data []byte) (string, bool) {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		if len(data) == 0 {
			return "", false
		}
		return string(data), true
	}
	return pretty.String(), true
}

func writeWorkflowArchive(w io.Writer, entries []workflow.VFSEntry) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		mode := entry.Mode.Perm()
		if mode == 0 {
			mode = 0o600
		}
		header := &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     entry.Path,
			Mode:     int64(mode),
			Size:     int64(len(entry.Data)),
			ModTime:  entry.MTime,
		}
		if err := tw.WriteHeader(header); err != nil {
			return errors.Join(err, tw.Close(), gz.Close())
		}
		if _, err := tw.Write(entry.Data); err != nil {
			return errors.Join(err, tw.Close(), gz.Close())
		}
	}
	return errors.Join(tw.Close(), gz.Close())
}

func workflowDirectoryEntries(fsys *workflow.VFS, key string) ([]views.WorkflowFile, error) {
	entries, err := fsys.ReadDir(key)
	if err != nil {
		return nil, err
	}
	out := make([]views.WorkflowFile, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		child := path.Join(key, entry.Name())
		if key == "." {
			child = entry.Name()
		}
		file := workflowFileView(child, info.Size(), info.Mode(), info.ModTime())
		if info.IsDir() {
			file.Mode = "dir"
		}
		out = append(out, file)
	}
	return out, nil
}

func workflowBinary(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	if !utf8.Valid(sample) {
		return true
	}
	return !printable(sample)
}

func printable(data []byte) bool {
	for _, value := range data {
		if value == 0 || value < 0x09 || (value > 0x0d && value < 0x20) {
			return false
		}
	}
	return true
}

func (s *Server) closeWorkflowStore(store workflow.Store) {
	if err := store.Close(); err != nil {
		s.log.Warn("workflow store close", "error", err)
	}
}

func (s *Server) handleWorkflow(w http.ResponseWriter, r *http.Request) {
	page := views.WorkflowPage{Page: s.page(r.Context(), "Endmin // Workflow", "workflow"), AgentDir: s.tenantLabel(s.opts.AgentDir)}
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
	page := views.WorkflowRunPage{Page: s.page(r.Context(), "Endmin // Workflow", "workflow"), Run: views.WorkflowRun{ID: id}}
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
	files, err := workflowRunFiles(store, id, true)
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
	knowledgePrefix := "runs/" + id + "/knowledge/"
	for _, file := range files {
		if strings.HasPrefix(file.Key, knowledgePrefix) {
			page.KnowledgeFiles = append(page.KnowledgeFiles, file)
			continue
		}
		page.Files = append(page.Files, file)
	}
	page.Knowledge = len(page.KnowledgeFiles) > 0
	if data, readErr := store.FS.ReadFile("runs/" + id + "/state.json"); readErr == nil {
		page.StateJSON, page.StateOK = workflowPrettyJSON(data)
	}
	s.render(w, r, http.StatusOK, views.WorkflowRunPageView(page))
}

func (s *Server) handleWorkflowFile(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("path")
	key, ok := workflowPath(raw)
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "Invalid workflow path")
		return
	}
	page := views.WorkflowFilePage{Page: s.page(r.Context(), "Endmin // Workflow", "workflow"), Key: key, Name: views.BaseName(key), Dir: views.DirName(key)}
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
