package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const historyBanner = "History is kept in memory for this server process."

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	page := s.historyPage(status, nil)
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
	page := s.historyPage("", trace)
	s.render(w, r, http.StatusOK, views.HistoryPageView(page))
}

func isHTMXFragment(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Boosted") != "true"
}

func (s *Server) historyPage(status string, trace *views.TracePage) views.HistoryPage {
	records := s.store.list()
	page := views.HistoryPage{
		Page:    s.page("Endmin // Run History", "history"),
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
		if status != "" && st.Status != status {
			continue
		}
		page.Runs = append(page.Runs, views.RunSummary{
			ID:       rec.runID,
			Task:     rec.taskText(),
			Driver:   st.Driver,
			Model:    st.Model,
			Tokens:   runTokens(st),
			Status:   st.Status,
			Started:  st.Started.Format("2006-01-02 15:04:05"),
			Duration: st.DurationLabel(),
			Active:   rec.runID == selected,
		})
	}
	return page
}

func runTokens(st views.StatusView) string {
	sum := st.Usage.Prompt + st.Usage.Completion
	if sum <= 0 {
		return "—"
	}
	return views.FormatTokens(sum)
}

func historyMetrics(records []*record) []views.Metric {
	var total, running, idle, failed int
	var ended int
	var duration time.Duration
	var tools, failedTools int
	var prompt, completion, used, size int64
	for _, rec := range records {
		st := rec.status()
		total++
		switch st.Status {
		case core.StatusRunning:
			running++
		case core.StatusIdle:
			idle++
		case core.StatusFailed:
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
			used, size = st.Usage.Used, st.Usage.Size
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
	if size > 0 {
		contextSide = "ctx " + views.FormatTokens(used) + " / " + views.FormatTokens(size)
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
		Driver:    st.Driver,
		Model:     st.Model,
		Status:    st.Status,
		Duration:  st.DurationLabel(),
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
	raw, err := json.Marshal(event.Data)
	if err != nil {
		return err.Error()
	}
	return views.Truncate(string(raw), 160)
}

func eventJSON(event core.Event) string {
	if event.Data == nil {
		return "null"
	}
	raw, err := json.MarshalIndent(event.Data, "", "  ")
	if err != nil {
		return err.Error()
	}
	return string(raw)
}
