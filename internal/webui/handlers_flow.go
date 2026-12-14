package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

func flowScripts() []string {
	return []string{"/static/flow.js"}
}

func flowStyles() []string {
	return []string{"/static/flow.css"}
}

func (s *Server) handleFlowList(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, views.FlowListPageView(s.flowListPage(r.Context())))
}

func (s *Server) flowListPage(ctx context.Context) views.FlowListPage {
	page := views.FlowListPage{
		Page:   s.page(ctx, "Endmin // Flows", "flows"),
		Banner: historyBanner,
	}
	for _, rec := range s.store.list() {
		st := rec.status()
		page.Runs = append(page.Runs, views.RunSummary{
			ID:        rec.runID,
			Task:      rec.taskText(),
			Driver:    st.Driver,
			Model:     st.ModelLabel(),
			Tokens:    st.TotalTokensLabel(),
			State:     st.State(),
			Started:   st.Started.Format("2006-01-02 15:04:05"),
			StartedAt: st.Started,
			EndedAt:   st.StopAt(),
			Duration:  st.DurationLabel(),
		})
	}
	return page
}

func (s *Server) handleFlowPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok := s.store.get(id)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	st := rec.status()
	page := s.page(r.Context(), "Endmin // Flow "+id, "flows")
	page.Scripts = flowScripts()
	page.Styles = flowStyles()
	s.render(w, r, http.StatusOK, views.FlowPageView(views.FlowPage{
		Page:         page,
		RunID:        rec.runID,
		Task:         rec.taskText(),
		Driver:       st.Driver,
		Model:        st.ModelLabel(),
		State:        st.State(),
		Duration:     st.DurationLabel(),
		Live:         !rec.isEnded(),
		StartedAt:    st.Started,
		EndedAt:      st.StopAt(),
		SnapshotURL:  "/runs/" + url.PathEscape(rec.runID) + "/flow",
		StreamURL:    "/runs/" + url.PathEscape(rec.runID) + "/flow/stream",
		TraceURL:     "/history/" + url.PathEscape(rec.runID),
		WorkspaceURL: "/workspace/" + url.PathEscape(rec.runID),
	}))
}

func (s *Server) handleFlowJSON(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.store.get(r.PathValue("id"))
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	if err := json.NewEncoder(w).Encode(rec.flowSnapshot(flowQuerySeq(r))); err != nil {
		s.log.Warn("flow json encode failed", "error", err)
	}
}

func (s *Server) handleFlowStream(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.store.get(r.PathValue("id"))
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	controller := http.NewResponseController(w)
	headers := w.Header()
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := controller.Flush(); err != nil {
		s.log.Warn("flow stream flush failed", "error", err)
		return
	}

	last := flowCursor(r)
	lastActivity := ""
	waiter, unregister := rec.wait()
	defer unregister()
	timer := time.NewTimer(sseHeartbeat)
	defer timer.Stop()

	for {
		delta := rec.flowSnapshot(last)
		if len(delta.Nodes)+len(delta.Edges) > 0 || delta.Activity != lastActivity {
			payload, err := json.Marshal(delta)
			if err != nil {
				s.log.Error("encode flow delta failed", "error", err)
				return
			}
			if err := writeSSE(w, controller, "flow", strconv.FormatUint(delta.Seq, 10), string(payload)); err != nil {
				return
			}
			lastActivity = delta.Activity
		}
		last = delta.Seq
		if delta.Ended {
			if err := writeSSE(w, controller, "end", strconv.FormatUint(delta.Seq, 10), "ended"); err != nil {
				s.log.Debug("flow stream end write failed", "error", err)
			}
			return
		}
		select {
		case <-waiter:
		case <-timer.C:
			if err := writeHeartbeat(w, controller); err != nil {
				return
			}
			timer.Reset(sseHeartbeat)
			continue
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		}
		coalesce := time.NewTimer(sseCoalesce)
		select {
		case <-coalesce.C:
		case <-r.Context().Done():
			coalesce.Stop()
			return
		case <-s.done:
			coalesce.Stop()
			return
		}
	}
}

func flowCursor(r *http.Request) uint64 {
	if value := strings.TrimSpace(r.Header.Get("Last-Event-ID")); value != "" {
		if seq, err := strconv.ParseUint(value, 10, 64); err == nil {
			return seq
		}
	}
	return flowQuerySeq(r)
}

func flowQuerySeq(r *http.Request) uint64 {
	seq, err := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("seq")), 10, 64)
	if err != nil {
		return 0
	}
	return seq
}
