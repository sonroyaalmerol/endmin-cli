package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	defaults := s.liveDefaults()
	page := views.ConfigPage{
		Page:           s.page(r.Context(), "Endmin // Config", "config"),
		Driver:         s.core.Driver(),
		AgentDir:       s.tenantLabel(s.opts.AgentDir),
		DefaultModel:   defaults.Model,
		DefaultEffort:  defaults.Effort,
		DefaultCwd:     s.tenantLabel(s.opts.DefaultCwd),
		AddDirs:        append([]string(nil), defaults.AddDirs...),
		PermissionWait: durationSetting(defaults.PermissionTimeout),
		CancelGrace:    durationSetting(defaults.CancelGrace),
		Models:         s.modelOptions(r.Context()),
		SettingsOn:     s.opts.Settings != nil,
		Writable:       s.remoteConfigWritable(r),
	}
	page.Groups, page.Skills = s.configGroups(r)
	page.Restart = s.configRestart(r)
	page.Secrets = s.configSecrets(r)
	page.ModelForm = s.configModelForm(r)
	page.Assignments = s.configAssignments(r)
	page.AntigravityOn = s.antigravityHome() != ""
	page.Antigravity = s.antigravityCard(r, "")
	page.Antigravity.Unavailable = r.URL.Query().Get("agy") == "unavailable"
	page.Quick = s.configQuickProvider(r)
	page.RoutingJSON, page.RoutingOK = readRouting(s.opts.AgentDir)
	for _, rec := range s.store.list() {
		page.PolicyCount += rec.policyViolations()
		if !page.ToolsKnown {
			if tools, ok := rec.latestTools(); ok {
				page.Tools = tools
				page.ToolsKnown = true
			}
		}
	}
	s.render(w, r, http.StatusOK, views.ConfigPageView(page))
}

func readRouting(agentDir string) (string, bool) {
	if agentDir == "" {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(agentDir, modelconfig.FileName))
	if err != nil {
		return "", false
	}
	return prettyJSON(data), true
}

func prettyJSON(data []byte) string {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		return string(data)
	}
	return pretty.String()
}

type configGroupSpec struct {
	ID          string
	Title       string
	Description string
	Keys        []string
}

var configGroupSpecs = []configGroupSpec{
	{
		ID:          "driver",
		Title:       "Driver",
		Description: "How the agent process is started.",
		Keys:        []string{"driver", "driver.command", "agy.path"},
	},
	{
		ID:          "run-defaults",
		Title:       "Run defaults",
		Description: "Applied to every run unless the run overrides them.",
		Keys:        []string{"default.effort", "permission.timeout", "cancel.grace", "add_dirs"},
	},
	{
		ID:          "web-server",
		Title:       "Web server",
		Description: "Listen address, concurrency and filesystem exposure.",
		Keys:        []string{"web.addr", "web.max_runs", "fs.advertise", "web.remote_config_writes"},
	},
	{
		ID:          "logging",
		Title:       "Logging",
		Description: "Server log verbosity.",
		Keys:        []string{"log.level"},
	},
}

func (s *Server) configGroups(r *http.Request) ([]views.ConfigGroup, []views.ConfigEntry) {
	if s.opts.Settings == nil {
		return nil, nil
	}
	entries, err := s.opts.Settings.Entries()
	if err != nil {
		s.log.Warn("settings: list entries", "error", err)
		return nil, nil
	}
	byKey := make(map[string]views.ConfigEntry, len(entries))
	skills := []views.ConfigEntry{}
	for _, entry := range entries {
		if s.opts.Tenant != nil && !tenantSettingWritable(entry.Key) {
			continue
		}
		if strings.HasPrefix(entry.Key, "skills.") {
			skills = append(skills, configEntry(entry, s.configEntryWritable(r, entry.Key)))
			continue
		}
		byKey[entry.Key] = configEntry(entry, s.configEntryWritable(r, entry.Key))
	}
	driver := byKey["driver"].Value
	if driver == "" {
		driver = s.core.Driver()
	}
	hidden := map[string]bool{"default.model": true}
	if driver != "agy" && driver != "acp" {
		hidden["driver.command"] = true
	}
	if driver != "agy" {
		hidden["agy.path"] = true
	}
	used := map[string]bool{}
	groups := make([]views.ConfigGroup, 0, len(configGroupSpecs)+1)
	for _, spec := range configGroupSpecs {
		group := views.ConfigGroup{ID: spec.ID, Title: spec.Title, Description: spec.Description}
		for _, key := range spec.Keys {
			used[key] = true
			if hidden[key] {
				continue
			}
			if entry, ok := byKey[key]; ok {
				group.Entries = append(group.Entries, entry)
			}
		}
		if len(group.Entries) > 0 {
			groups = append(groups, group)
		}
	}
	other := views.ConfigGroup{ID: "other", Title: "Other", Description: "Settings without a dedicated group."}
	for _, entry := range entries {
		if used[entry.Key] || hidden[entry.Key] || strings.HasPrefix(entry.Key, "skills.") {
			continue
		}
		if s.opts.Tenant != nil && !tenantSettingWritable(entry.Key) {
			continue
		}
		other.Entries = append(other.Entries, byKey[entry.Key])
	}
	if len(other.Entries) > 0 {
		groups = append(groups, other)
	}
	return groups, skills
}

func (s *Server) configGroup(r *http.Request, id string) (views.ConfigGroup, bool) {
	groups, _ := s.configGroups(r)
	for _, group := range groups {
		if group.ID == id {
			return group, true
		}
	}
	return views.ConfigGroup{}, false
}

func (s *Server) configSecrets(r *http.Request) []views.ConfigSecret {
	if s.opts.Settings == nil {
		return nil
	}
	names, err := s.configSecretNames()
	if err != nil {
		s.log.Warn("settings: list secrets", "error", err)
		return nil
	}
	out := make([]views.ConfigSecret, 0, len(names))
	for _, name := range names {
		out = append(out, s.configSecretRow(r, name))
	}
	return out
}

func durationSetting(value time.Duration) string {
	if value <= 0 {
		return "driver default"
	}
	return value.String()
}

func runCountMessage(count int, past, empty string) string {
	switch count {
	case 0:
		return empty
	case 1:
		return past + " 1 run"
	default:
		return fmt.Sprintf("%s %d runs", past, count)
	}
}

func (s *Server) handleConfigRestart(w http.ResponseWriter, r *http.Request) {
	if s.opts.Settings == nil {
		s.fail(w, r, http.StatusNotFound, "Settings are not available")
		return
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return
	}
	restart := s.opts.Restart
	if restart == nil {
		s.fail(w, r, http.StatusNotImplemented, "Restart is not supported by this process")
		return
	}
	address := s.restartAddress(s.pendingRestart())
	s.renderAt(w, r, http.StatusAccepted, views.ConfigRestarting(address, s.opts.Tenant != nil))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	s.wg.Go(func() {
		if err := restart(); err != nil {
			s.log.Error("restart failed", "error", err)
		}
	})
}

func (s *Server) handleAbortAll(w http.ResponseWriter, r *http.Request) {
	aborted := 0
	for _, run := range s.core.Runs() {
		rec, _ := s.store.get(run.ID())
		s.abortRun(r.Context(), rec, run)
		aborted++
	}
	s.renderToast(w, r, runCountMessage(aborted, "Aborted", "No live runs to abort"), "ok")
}

func (s *Server) handleCloseFinished(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	closed := 0
	failed := 0
	for _, run := range s.core.Runs() {
		state := run.State()
		if state.Status != core.StatusIdle && state.Status != core.StatusFailed {
			continue
		}
		if err := run.Close(ctx); err != nil {
			failed++
			continue
		}
		closed++
	}
	message := runCountMessage(closed, "Closed", "No finished runs to close")
	level := "ok"
	if failed > 0 {
		message += fmt.Sprintf(" · %d failed", failed)
		level = "error"
	}
	s.renderToast(w, r, message, level)
}
