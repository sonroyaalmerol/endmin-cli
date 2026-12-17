package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const historyBanner = "History is kept in memory for this server process."

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	page := s.historyPage(r.Context(), status, nil)
	if isHTMXFragment(r) {
		s.render(w, r, http.StatusOK, views.HistoryTable(page))
		return
	}
	s.render(w, r, http.StatusOK, views.HistoryPageView(page))
}

func (s *Server) handleHistoryRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok := s.store.get(id)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	trace := s.tracePage(rec, strings.TrimSpace(r.URL.Query().Get("type")))
	if isHTMXFragment(r) {
		s.render(w, r, http.StatusOK, views.TracePane(*trace))
		return
	}
	page := s.historyPage(r.Context(), "", trace)
	s.render(w, r, http.StatusOK, views.HistoryPageView(page))
}

func isHTMXFragment(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Boosted") != "true"
}

func (s *Server) historyPage(ctx context.Context, status string, trace *views.TracePage) views.HistoryPage {
	records := s.store.list()
	page := views.HistoryPage{
		Page:    s.page(ctx, "Endmin // Run History", "history"),
		Banner:  historyBanner,
		Filter:  status,
		Metrics: historyMetrics(records),
		Trace:   trace,
	}
	selected := ""
	if trace != nil {
		selected = trace.RunID
	}
	for _, rec := range records {
		st := rec.status()
		if status != "" && st.State().Key != status {
			continue
		}
		page.Runs = append(page.Runs, views.RunSummary{
			ID:        rec.runID,
			Task:      rec.taskText(),
			Model:     st.ModelLabel(),
			Tokens:    st.TotalTokensLabel(),
			State:     st.State(),
			Started:   st.Started.Format("2006-01-02 15:04:05"),
			StartedAt: st.Started,
			EndedAt:   st.StopAt(),
			Duration:  st.DurationLabel(),
			Active:    rec.runID == selected,
		})
	}
	return page
}

func historyMetrics(records []*record) []views.Metric {
	var total, running, idle, failed int
	var ended int
	var duration time.Duration
	var tools, failedTools int
	var prompt, completion int64
	latestContext := "—"
	for _, rec := range records {
		st := rec.status()
		total++
		switch st.State().Key {
		case views.StateRunning:
			running++
		case views.StateIdle:
			idle++
		case views.StateFailed:
			failed++
		}
		if !st.Started.IsZero() && !st.Ended.IsZero() {
			ended++
			duration += st.Ended.Sub(st.Started)
		}
		tools += st.ToolCalls
		failedTools += st.FailedToolCalls
		prompt += st.Usage.Prompt
		completion += st.Usage.Completion
		if st.Usage.Size > 0 {
			latestContext = st.ContextLabel()
		}
	}
	avg := "—"
	if ended > 0 {
		avg = views.FormatDuration(duration / time.Duration(ended))
	}
	tokens := "—"
	if prompt+completion > 0 {
		tokens = views.FormatTokens(prompt + completion)
	}
	contextSide := "no usage reported"
	if latestContext != "—" {
		contextSide = "ctx " + latestContext
	}
	return []views.Metric{
		{Label: "Runs", Value: strconv.Itoa(total), Side: fmt.Sprintf("%d running · %d idle · %d failed", running, idle, failed)},
		{Label: "Avg Duration", Value: avg, Side: fmt.Sprintf("%d ended", ended)},
		{Label: "Tool Calls", Value: strconv.Itoa(tools), Side: fmt.Sprintf("%d failed", failedTools)},
		{Label: "Tokens", Value: tokens, Side: contextSide},
	}
}

func (s *Server) tracePage(rec *record, filter string) *views.TracePage {
	st := rec.status()
	events, truncated := rec.traceEvents()
	page := &views.TracePage{
		RunID:     rec.runID,
		Task:      rec.taskText(),
		Model:     st.Model,
		State:     st.State(),
		Duration:  st.DurationLabel(),
		StartedAt: st.Started,
		EndedAt:   st.StopAt(),
		Filter:    filter,
		Truncated: truncated,
		Total:     len(events),
	}
	types := map[string]bool{}
	for i, event := range events {
		types[event.Type] = true
		if filter != "" && event.Type != filter {
			continue
		}
		page.Events = append(page.Events, views.TraceEvent{
			Index:   i + 1,
			Type:    event.Type,
			Time:    eventTime(event),
			Summary: eventSummary(event),
			JSON:    eventJSON(event),
		})
	}
	for typ := range types {
		page.Types = append(page.Types, typ)
	}
	sort.Strings(page.Types)
	return page
}

func eventTime(event core.Event) string {
	at := event.Time
	if at.IsZero() {
		return "—"
	}
	return at.Format("15:04:05.000")
}

func eventSummary(event core.Event) string {
	raw, err := json.Marshal(plainData(event.Data))
	if err != nil {
		return err.Error()
	}
	return views.Truncate(string(raw), 160)
}

func eventJSON(event core.Event) string {
	if event.Data == nil {
		return "null"
	}
	raw, err := json.MarshalIndent(plainData(event.Data), "", "  ")
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

const defaultMaxRuns = 200

type store struct {
	mu    sync.Mutex
	runs  map[string]*record
	order []string
	max   int
	wg    sync.WaitGroup
}

func newStore(max int) *store {
	if max <= 0 {
		max = defaultMaxRuns
	}
	return &store{runs: map[string]*record{}, max: max}
}

func (s *store) add(rec *record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.runs[rec.runID]; !exists {
		s.order = append(s.order, rec.runID)
	}
	s.runs[rec.runID] = rec
	s.evictLocked()
	s.wg.Go(func() {
		defer base.Recover(func(err error) {
			slog.Default().Error("record consumer panic", "run", rec.runID, "error", err)
		})
		rec.consume()
	})
}

func (s *store) get(id string) (*record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.runs[id]
	return rec, ok
}

func (s *store) list() []*record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*record, 0, len(s.order))
	for _, v := range slices.Backward(s.order) {
		if rec := s.runs[v]; rec != nil {
			out = append(out, rec)
		}
	}
	return out
}

func (s *store) close() {
	s.wg.Wait()
}

func (s *store) evictLocked() {
	for len(s.order) > s.max {
		index := -1
		for i, id := range s.order {
			if rec := s.runs[id]; rec != nil && rec.isEnded() {
				index = i
				break
			}
		}
		if index < 0 {
			return
		}
		id := s.order[index]
		s.order = append(s.order[:index], s.order[index+1:]...)
		delete(s.runs, id)
	}
}
