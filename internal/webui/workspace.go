package webui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/a-h/templ"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	p := s.page(r.Context(), "Endmin // Workspace", "workspace")
	ws := views.Workspace{Runs: s.runLinks(""), Composer: s.composerFor(r.Context(), nil, "")}
	s.render(w, r, http.StatusOK, views.WorkspacePage(p, ws))
}

func (s *Server) handleWorkspaceRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok := s.store.get(id)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	items, chrome, _, seq := rec.snapshot(0)
	p := s.page(r.Context(), "Endmin // Workspace", "workspace")
	p.HasRun = true
	p.RunID = id
	p.Status = chrome.Status
	p.StreamURL = "/runs/" + url.PathEscape(id) + "/stream?seq=" + strconv.FormatUint(seq, 10) + "&n=" + strconv.Itoa(len(items))
	ws := views.Workspace{
		RunID:    id,
		Task:     chrome.Task,
		Status:   chrome.Status,
		Chrome:   chrome,
		Items:    items,
		Seq:      seq,
		N:        len(items),
		Runs:     s.runLinks(id),
		Composer: s.composerFor(r.Context(), rec, ""),
	}
	s.render(w, r, http.StatusOK, views.WorkspacePage(p, ws))
}

func (s *Server) handleConversations(w http.ResponseWriter, r *http.Request) {
	active := strings.TrimSpace(r.URL.Query().Get("active"))
	s.render(w, r, http.StatusOK, views.ConversationList(s.runLinks(active), active))
}

func (s *Server) handleTool(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.store.get(r.PathValue("id"))
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	view, ok := rec.toolView(r.PathValue("tool"))
	if !ok || view.Tool == nil {
		s.fail(w, r, http.StatusNotFound, "Tool call not found")
		return
	}
	s.render(w, r, http.StatusOK, views.ToolInspector(*view.Tool))
}

func (s *Server) handleStartRun(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	with, err := formAttached(r)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	task := core.Task{
		Images:  with.Images,
		Files:   with.Files,
		Text:    strings.TrimSpace(r.FormValue("text")),
		Cwd:     strings.TrimSpace(r.FormValue("cwd")),
		AddDirs: parseAddDirs(r.FormValue("add_dirs")),
		Model:   strings.TrimSpace(r.FormValue("model")),
		Effort:  strings.TrimSpace(r.FormValue("effort")),
		// The run page shows the host's questions as cards to answer.
		Interactive: true,
	}
	if s.opts.Tenant != nil {
		cwd, err := s.tenantDir(task.Cwd)
		if err != nil {
			s.fail(w, r, http.StatusForbidden, "The working directory must be inside your home directory")
			return
		}
		task.Cwd = cwd
		dirs := make([]string, 0, len(task.AddDirs))
		for _, dir := range task.AddDirs {
			resolved, err := s.tenantDir(dir)
			if err != nil {
				s.fail(w, r, http.StatusForbidden, "Every added directory must be inside your home directory: "+dir)
				return
			}
			dirs = append(dirs, resolved)
		}
		task.AddDirs = dirs
	}
	run, err := s.core.StartRun(context.WithoutCancel(r.Context()), task)
	if err != nil {
		if s.composerError(w, r, task, err) {
			return
		}
		s.fail(w, r, statusFor(err), err.Error())
		return
	}
	rec := newRecord(run.Events(), run, run.ID(), task, s.now())
	s.store.add(rec)
	location := "/workspace/" + url.PathEscape(run.ID())
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", location)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// maxFormImages and maxFormFiles bound what one message may carry.
const (
	maxFormImages = 8
	maxFormFiles  = 20
)

// formAttached is what goes with a composer form. Files come with their
// content, never as a path: the browser's machine may not be this one, and a
// path would let a form read files here.
func formAttached(r *http.Request) (core.Attached, error) {
	images, err := formImages(r)
	if err != nil {
		return core.Attached{}, err
	}
	with := core.Attached{Images: images}
	names, labels, contents := r.Form["file_name"], r.Form["file_label"], r.Form["file_data"]
	if len(names) != len(contents) || len(names) != len(labels) || len(names) > maxFormFiles {
		return core.Attached{}, fmt.Errorf("a message takes at most %d files, each with its name and content", maxFormFiles)
	}
	for i, name := range names {
		content, err := base64.StdEncoding.DecodeString(contents[i])
		if err != nil {
			return core.Attached{}, fmt.Errorf("file %d: %w", i+1, err)
		}
		with.Files = append(with.Files, core.Attachment{Label: labels[i], Name: name, Content: base.Own(content)})
	}
	return with, nil
}

// formImages are the images of a composer form: data: URLs in its "image"
// fields, made ready for a model.
func formImages(r *http.Request) ([]llm.Image, error) {
	values := r.Form["image"]
	if len(values) > maxFormImages {
		return nil, fmt.Errorf("a message takes at most %d images", maxFormImages)
	}
	out := make([]llm.Image, 0, len(values))
	for i, value := range values {
		head, data, ok := strings.Cut(value, ",")
		kind, isBase64 := strings.CutSuffix(strings.TrimPrefix(head, "data:"), ";base64")
		if !ok || !isBase64 || !strings.HasPrefix(head, "data:image/") {
			return nil, fmt.Errorf("image %d is not a data: URL", i+1)
		}
		img, err := llm.DecodeImage(kind, data)
		if err != nil {
			return nil, fmt.Errorf("image %d: %w", i+1, err)
		}
		out = append(out, img)
	}
	return out, nil
}

func parseAddDirs(value string) []string {
	var out []string
	for line := range strings.SplitSeq(value, "\n") {
		for part := range strings.SplitSeq(line, ",") {
			dir := strings.TrimSpace(part)
			if dir == "" {
				continue
			}
			out = append(out, dir)
		}
	}
	return out
}

func (s *Server) handleInput(w http.ResponseWriter, r *http.Request) {
	rec, run, ok := s.recordFor(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	text := strings.TrimSpace(r.FormValue("text"))
	with, err := formAttached(r)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if text == "" && len(with.Images)+len(with.Files) == 0 {
		s.fail(w, r, http.StatusBadRequest, "Directive text is required")
		return
	}
	mode := parseDeliveryMode(r.FormValue("mode"))
	ctx := context.WithoutCancel(r.Context())
	if mode == core.DeliverAsFollowUp {
		err = run.FollowUpWith(ctx, text, with)
	} else {
		err = run.SteerWith(ctx, text, with)
	}
	if err != nil {
		s.fail(w, r, statusFor(err), err.Error())
		return
	}
	s.render(w, r, http.StatusOK, views.ComposerBox(s.composerFor(r.Context(), rec, mode)))
}

func (s *Server) handleClearQueue(w http.ResponseWriter, r *http.Request) {
	_, run, ok := s.recordFor(w, r)
	if !ok {
		return
	}
	queue, err := run.ClearQueue(context.WithoutCancel(r.Context()))
	if err != nil {
		s.fail(w, r, statusFor(err), err.Error())
		return
	}
	writeQueueJSON(w, queue)
}

func writeQueueJSON(w http.ResponseWriter, queue core.Queue) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(normalizeQueue(queue)); err != nil {
		return
	}
}

func writeQueueHeader(w http.ResponseWriter, queue core.Queue) {
	data, err := json.Marshal(normalizeQueue(queue))
	if err != nil {
		return
	}
	w.Header().Set("X-Queue-Restored", string(data))
}

func (s *Server) handleAbort(w http.ResponseWriter, r *http.Request) {
	rec, run, ok := s.recordFor(w, r)
	if !ok {
		return
	}
	restored := s.abortRun(r.Context(), rec, run)
	if r.Header.Get("HX-Request") == "true" {
		writeQueueHeader(w, restored)
		s.renderRunChrome(w, r, rec)
		return
	}
	writeQueueJSON(w, restored)
}

type queueClearer interface {
	ClearQueue(context.Context) (core.Queue, error)
}

func (s *Server) abortRun(parent context.Context, rec *record, run aborter) core.Queue {
	restored := core.Queue{Steering: []string{}, FollowUp: []string{}}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), agent.DefaultCancelGrace+5*time.Second)
	if clearer, ok := run.(queueClearer); ok {
		if queue, err := clearer.ClearQueue(ctx); err == nil {
			restored = normalizeQueue(queue)
		}
	}
	report := func(err error) {
		runID := ""
		if rec != nil {
			runID = rec.runID
			rec.addRunNotice("error", "Abort failed", err.Error())
		}
		s.log.Error("abort run", "run", runID, "error", err)
	}
	s.wg.Go(func() {
		defer cancel()
		defer base.Recover(report)
		if err := run.Abort(ctx); err != nil {
			report(err)
		}
	})
	return restored
}

func (s *Server) handleClose(w http.ResponseWriter, r *http.Request) {
	rec, run, ok := s.recordFor(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	if err := run.Close(ctx); err != nil {
		s.fail(w, r, statusFor(err), err.Error())
		return
	}
	s.renderRunChrome(w, r, rec)
}

func (s *Server) renderRunChrome(w http.ResponseWriter, r *http.Request, rec *record) {
	_, chrome, _, _ := rec.snapshot(0)
	s.renderFragments(w, r, views.RunStatus(chrome.Status, rec.runID), views.ConversationHeaderOOB(chrome), views.OverviewOOB(chrome))
}

func (s *Server) handleModel(w http.ResponseWriter, r *http.Request) {
	rec, run, ok := s.recordFor(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	model := strings.TrimSpace(r.FormValue("model"))
	if err := run.SetModel(context.WithoutCancel(r.Context()), model); err != nil {
		s.fail(w, r, statusFor(err), err.Error())
		return
	}
	s.renderRunChrome(w, r, rec)
}

func (s *Server) handleEffort(w http.ResponseWriter, r *http.Request) {
	rec, run, ok := s.recordFor(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	effort := strings.TrimSpace(r.FormValue("effort"))
	if err := run.SetEffort(context.WithoutCancel(r.Context()), effort); err != nil {
		s.fail(w, r, statusFor(err), err.Error())
		return
	}
	s.renderRunChrome(w, r, rec)
}

func (s *Server) handlePermission(w http.ResponseWriter, r *http.Request) {
	rec, run, ok := s.recordFor(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	option := strings.TrimSpace(r.FormValue("option"))
	if option == "" {
		s.fail(w, r, http.StatusBadRequest, "Permission option is required")
		return
	}
	req := r.PathValue("req")
	if err := run.RespondPermission(req, option); err != nil {
		s.fail(w, r, statusFor(err), err.Error())
		return
	}
	view, ok := rec.resolvePermission(req, option)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Permission request not found")
		return
	}
	s.render(w, r, http.StatusOK, views.StreamItemView(view, rec.runID, !rec.isEnded()))
}

func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	rec, run, ok := s.recordFor(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	req := r.PathValue("req")
	value := r.FormValue("value")
	answerOK := r.FormValue("ok") != "false"
	if err := run.RespondUI(req, value, answerOK); err != nil {
		s.fail(w, r, statusFor(err), err.Error())
		return
	}
	view, ok := rec.resolveUI(req, value, answerOK)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Operator request not found")
		return
	}
	s.render(w, r, http.StatusOK, views.StreamItemView(view, rec.runID, !rec.isEnded()))
}

func (s *Server) recordFor(w http.ResponseWriter, r *http.Request) (*record, *core.Run, bool) {
	id := r.PathValue("id")
	rec, ok := s.store.get(id)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return nil, nil, false
	}
	run, err := s.core.Run(id)
	if err != nil {
		s.fail(w, r, http.StatusConflict, "Run is closed")
		return nil, nil, false
	}
	return rec, run, true
}

func (s *Server) page(ctx context.Context, title, active string) views.Page {
	repo := s.opts.DefaultCwd
	if strings.TrimSpace(repo) == "" {
		repo = s.opts.AgentDir
	}
	page := views.Page{Title: title, Active: active, Repo: s.tenantLabel(repo), AssetVersion: s.assets.version}
	if s.opts.Tenant != nil {
		page.Tenant = true
		page.Username = s.opts.Tenant.Username
		page.Admin = s.opts.Tenant.Admin
	}
	if identity, ok := identityFrom(ctx); ok {
		page.Username = identity.username
		page.Admin = identity.admin
	}
	for _, rec := range s.store.list() {
		state := rec.status().State()
		switch state.Key {
		case views.StateRunning:
			page.Status.AggRunning++
		case views.StateWaiting:
			page.Status.AggWaiting++
		}
	}
	return page
}

func (s *Server) runLinks(active string) []views.RunLink {
	records := s.store.list()
	out := make([]views.RunLink, 0, len(records))
	for _, rec := range records {
		out = append(out, rec.link(active))
	}
	return out
}

func parseDeliveryMode(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), core.DeliverAsFollowUp) {
		return core.DeliverAsFollowUp
	}
	return core.DeliverAsSteer
}

func (s *Server) composerFor(ctx context.Context, rec *record, mode string) views.Composer {
	defaults := s.liveDefaults()
	composer := views.Composer{
		Cwd:     s.tenantLabel(s.opts.DefaultCwd),
		AddDirs: strings.Join(defaults.AddDirs, "\n"),
		Model:   defaults.Model,
		Effort:  defaults.Effort,
		Mode:    core.DeliverAsSteer,
		Models:  s.modelOptions(ctx),
	}
	if s.opts.Tenant != nil {
		composer.AddDirs = ""
	}
	if rec == nil {
		return composer
	}
	status := rec.status()
	composer.RunID = rec.runID
	composer.Live = status.Live()
	composer.Closable = status.Closable
	composer.Started = true
	composer.Mode = defaultDeliveryMode(status.Live(), mode)
	composer.Cwd = rec.task.Cwd
	composer.AddDirs = strings.Join(rec.task.AddDirs, "\n")
	if composer.Cwd == "" {
		composer.Cwd = s.opts.DefaultCwd
	}
	if s.opts.Tenant != nil {
		composer.Cwd = s.tenantLabel(composer.Cwd)
		dirs := make([]string, 0, len(rec.task.AddDirs))
		for _, dir := range rec.task.AddDirs {
			dirs = append(dirs, s.tenantLabel(dir))
		}
		composer.AddDirs = strings.Join(dirs, "\n")
	}
	if status.Model != "" {
		composer.Model = status.Model
	}
	if status.Effort != "" {
		composer.Effort = status.Effort
	}
	return composer
}

func defaultDeliveryMode(live bool, mode string) string {
	if strings.TrimSpace(mode) != "" {
		return parseDeliveryMode(mode)
	}
	if live {
		return core.DeliverAsSteer
	}
	return core.DeliverAsFollowUp
}

// modelOptions lists every model a run may use, keyed uniformly by
// <provider>/<id> whatever backend serves it.
func (s *Server) modelOptions(ctx context.Context) []views.ModelOption {
	models := s.cachedModels(ctx)
	out := make([]views.ModelOption, 0, len(models))
	seen := map[string]bool{}
	for _, model := range models {
		key := spec.NormalizeModelKey(model.ID)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		name := model.Name
		if name == "" {
			name = key
		}
		out = append(out, views.ModelOption{ID: key, Name: name})
	}
	cat := s.assignmentCatalog(ctx)
	for _, entry := range cat.entries {
		if seen[entry.Key] {
			continue
		}
		if ok, _ := cat.runnable(entry.Key, spec.Primary); !ok {
			continue
		}
		seen[entry.Key] = true
		name := entry.Label
		if name == "" {
			name = entry.Key
		}
		out = append(out, views.ModelOption{ID: entry.Key, Name: name})
	}
	if def := strings.TrimSpace(s.liveDefaults().Model); def != "" {
		key := spec.NormalizeModelKey(def)
		if key != "" && !seen[key] {
			out = append(out, views.ModelOption{ID: key, Name: key})
		}
	}
	return out
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, component templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := component.Render(r.Context(), w); err != nil {
		s.log.Error("render failed", "error", err, "path", r.URL.Path)
	}
}

func (s *Server) renderFragments(w http.ResponseWriter, r *http.Request, components ...templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	for _, component := range components {
		if err := component.Render(r.Context(), w); err != nil {
			s.log.Error("render fragment failed", "error", err, "path", r.URL.Path)
			return
		}
	}
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Retarget", "#toasts")
		w.Header().Set("HX-Reswap", "beforeend")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		if err := views.Toast(message, "error").Render(r.Context(), w); err != nil {
			s.log.Error("render toast failed", "error", err)
		}
		return
	}
	http.Error(w, message, status)
}

func (s *Server) composerError(w http.ResponseWriter, r *http.Request, task core.Task, err error) bool {
	var primaryErr *core.ErrPrimaryModel
	if !errors.As(err, &primaryErr) && !errors.Is(err, core.ErrNoPrimaryModel) {
		return false
	}
	if r.Header.Get("HX-Request") != "true" {
		return false
	}
	composer := s.composerFor(r.Context(), nil, core.DeliverAsSteer)
	composer.Error = err.Error()
	if text := strings.TrimSpace(task.Text); text != "" {
		composer.Text = text
	}
	if task.Model != "" {
		composer.Model = task.Model
	}
	if task.Cwd != "" {
		composer.Cwd = s.tenantLabel(task.Cwd)
	}
	composer.AddDirs = strings.Join(task.AddDirs, "\n")
	if s.opts.Tenant != nil {
		composer.AddDirs = ""
	}
	w.Header().Set("HX-Retarget", "#composer")
	w.Header().Set("HX-Reswap", "outerHTML")
	s.render(w, r, http.StatusOK, views.ComposerBox(composer))
	return true
}

func statusFor(err error) int {
	var primaryErr *core.ErrPrimaryModel
	switch {
	case errors.As(err, &primaryErr):
		return http.StatusBadRequest
	case errors.Is(err, core.ErrEmptyTask),
		errors.Is(err, core.ErrInvalidOption),
		errors.Is(err, agent.ErrInvalidOption),
		errors.Is(err, core.ErrNilContext):
		return http.StatusBadRequest
	case errors.Is(err, core.ErrClosed):
		return http.StatusConflict
	case errors.Is(err, core.ErrNotFound),
		errors.Is(err, agent.ErrNotFound),
		errors.Is(err, core.ErrUIRequest):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

type aborter interface {
	Abort(context.Context) error
}

const maxDirEntries = 2000

func (s *Server) handleDirs(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	browser := s.dirBrowser(query.Get("path"), query.Get("target"), query.Get("hidden") == "1")
	s.render(w, r, http.StatusOK, views.DirBrowserBody(browser))
}

func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	target := r.FormValue("target")
	hidden := r.FormValue("hidden") == "1"
	base := s.resolveDir(r.FormValue("path"))
	name := strings.TrimSpace(r.FormValue("name"))
	if err := validDirName(name); err != nil {
		browser := s.dirBrowser(base, target, hidden)
		browser.Error = err.Error()
		browser.NewName = name
		s.render(w, r, http.StatusOK, views.DirBrowserBody(browser))
		return
	}
	created := filepath.Join(base, name)
	perm := fs.FileMode(0o755)
	if s.opts.Tenant != nil {
		perm = 0o700
	}
	if err := os.Mkdir(created, perm); err != nil {
		browser := s.dirBrowser(base, target, hidden)
		browser.Error = "Could not create folder: " + mkdirMessage(err)
		browser.NewName = name
		s.render(w, r, http.StatusOK, views.DirBrowserBody(browser))
		return
	}
	browser := s.dirBrowser(created, target, hidden)
	browser.Notice = "Created " + s.tenantLabel(created)
	s.render(w, r, http.StatusOK, views.DirBrowserBody(browser))
}

func validDirName(name string) error {
	switch {
	case name == "":
		return errors.New("Folder name is required")
	case name == "." || name == "..":
		return errors.New("Folder name cannot be . or ..")
	case strings.ContainsAny(name, `/\`+"\x00"):
		return errors.New("Folder name cannot contain slashes")
	case len(name) > 255:
		return errors.New("Folder name is too long")
	}
	return nil
}

func mkdirMessage(err error) string {
	switch {
	case errors.Is(err, fs.ErrExist):
		return "it already exists"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, fs.ErrNotExist):
		return "the parent folder does not exist"
	}
	return err.Error()
}

func (s *Server) resolveDir(raw string) string {
	if s.opts.Tenant != nil {
		return s.tenantPath(raw)
	}
	value := strings.TrimSpace(raw)
	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		home = ""
	}
	if value == "~" || strings.HasPrefix(value, "~/") {
		if home != "" {
			value = filepath.Join(home, strings.TrimPrefix(value, "~"))
		}
	}
	if value == "" {
		value = s.opts.DefaultCwd
	}
	if value == "" {
		value = home
	}
	if value == "" {
		value = string(filepath.Separator)
	}
	if !filepath.IsAbs(value) {
		if abs, err := filepath.Abs(value); err == nil {
			value = abs
		}
	}
	return filepath.Clean(value)
}

func (s *Server) dirBrowser(raw, target string, hidden bool) views.DirBrowser {
	path := s.resolveDir(raw)
	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		home = ""
	}
	display := path
	browser := views.DirBrowser{
		Path:   path,
		Target: views.DirTarget(target),
		Hidden: hidden,
		Home:   home,
		Crumbs: dirCrumbs(path),
	}
	if s.opts.Tenant != nil {
		display = s.tenantLabel(path)
		browser.Path = display
		browser.Home = s.tenantLabel(s.tenantRoot)
		browser.Crumbs = tenantCrumbs(s.tenantRoot, path)
	}
	if parent := filepath.Dir(path); parent != path {
		if s.opts.Tenant == nil || path != s.tenantRoot {
			browser.Parent = parent
			if s.opts.Tenant != nil {
				browser.Parent = s.tenantLabel(parent)
			}
		}
	}
	info, err := os.Stat(path)
	switch {
	case err != nil:
		browser.Error = dirErrorMessage(display, err)
		return browser
	case !info.IsDir():
		browser.Error = display + " is not a folder"
		return browser
	}
	browser.Exists = true
	entries, err := os.ReadDir(path)
	if err != nil {
		browser.Error = dirErrorMessage(display, err)
		return browser
	}
	for _, entry := range entries {
		name := entry.Name()
		isHidden := strings.HasPrefix(name, ".")
		if isHidden && !hidden {
			browser.HiddenCount++
			continue
		}
		child := filepath.Join(path, name)
		isDir := entry.IsDir()
		link := entry.Type()&fs.ModeSymlink != 0
		if link {
			if target, statErr := os.Stat(child); statErr == nil && target.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			browser.FileCount++
			continue
		}
		if len(browser.Entries) >= maxDirEntries {
			browser.Truncated = true
			continue
		}
		entryPath := child
		if s.opts.Tenant != nil {
			entryPath = s.tenantLabel(child)
		}
		browser.Entries = append(browser.Entries, views.DirEntry{Name: name, Path: entryPath, Hidden: isHidden, Link: link})
	}
	sort.SliceStable(browser.Entries, func(i, j int) bool {
		return strings.ToLower(browser.Entries[i].Name) < strings.ToLower(browser.Entries[j].Name)
	})
	return browser
}

func dirErrorMessage(path string, err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return path + " does not exist"
	case errors.Is(err, fs.ErrPermission):
		return "Permission denied: " + path
	}
	return err.Error()
}

func dirCrumbs(path string) []views.DirEntry {
	volume := filepath.VolumeName(path)
	rest := strings.TrimPrefix(path, volume)
	root := volume + string(filepath.Separator)
	crumbs := []views.DirEntry{{Name: root, Path: root}}
	current := root
	for part := range strings.SplitSeq(rest, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		crumbs = append(crumbs, views.DirEntry{Name: part, Path: current})
	}
	return crumbs
}
