package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	page := views.ConfigPage{
		Page:           s.page("Endmin // Config", "config"),
		Driver:         s.core.Driver(),
		AgentDir:       s.opts.AgentDir,
		DefaultModel:   s.opts.DefaultModel,
		DefaultEffort:  s.opts.DefaultEffort,
		DefaultCwd:     s.opts.DefaultCwd,
		AddDirs:        append([]string(nil), s.opts.AddDirs...),
		PermissionWait: durationSetting(s.opts.PermissionTimeout),
		CancelGrace:    durationSetting(s.opts.CancelGrace),
		Models:         s.modelOptions(r.Context()),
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
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		return string(data), true
	}
	return pretty.String(), true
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
