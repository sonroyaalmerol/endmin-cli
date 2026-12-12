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
		Page:           s.page("Endmin // Config", "config"),
		Driver:         s.core.Driver(),
		AgentDir:       s.opts.AgentDir,
		DefaultModel:   defaults.Model,
		DefaultEffort:  defaults.Effort,
		DefaultCwd:     s.opts.DefaultCwd,
		AddDirs:        append([]string(nil), defaults.AddDirs...),
		PermissionWait: durationSetting(defaults.PermissionTimeout),
		CancelGrace:    durationSetting(defaults.CancelGrace),
		Models:         s.modelOptions(r.Context()),
		SettingsOn:     s.opts.Settings != nil,
		Writable:       s.remoteConfigWritable(r),
	}
	page.Runtime, page.Skills = s.configGroups(r)
	page.Secrets = s.configSecrets(r)
	if s.opts.Settings != nil {
		doc, err := s.modelDocText()
		if err != nil {
			s.log.Warn("settings: read the model config", "error", err)
		}
		page.ModelDoc = doc
	}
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

func (s *Server) configGroups(r *http.Request) (runtime, skills []views.ConfigEntry) {
	if s.opts.Settings == nil {
		return nil, nil
	}
	entries, err := s.opts.Settings.Entries()
	if err != nil {
		s.log.Warn("settings: list entries", "error", err)
		return nil, nil
	}
	for _, entry := range entries {
		view := configEntry(entry, s.configEntryWritable(r, entry.Key))
		if strings.HasPrefix(entry.Key, "skills.") {
			skills = append(skills, view)
			continue
		}
		runtime = append(runtime, view)
	}
	return runtime, skills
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
