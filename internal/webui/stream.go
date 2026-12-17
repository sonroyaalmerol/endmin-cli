package webui

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const sseHeartbeat = 15 * time.Second
const sseCoalesce = 75 * time.Millisecond

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.store.get(r.PathValue("id"))
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	defer s.opts.Viewers.Join(r.PathValue("id"), viewerOf(r))()
	controller := http.NewResponseController(w)
	headers := w.Header()
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := controller.Flush(); err != nil {
		s.log.Warn("stream flush failed", "error", err)
		return
	}

	lastSeq, appended := streamCursor(r)
	lastStatus := ""
	var lastPanesStamp uint64
	lastRestored := rec.restoredMark()
	waiter, unregister := rec.wait()
	defer unregister()
	timer := time.NewTimer(sseHeartbeat)
	defer timer.Stop()

	for {
		items, chrome, ended, now := rec.snapshot(lastSeq)
		live := chrome.Status.Live()
		for _, it := range items {
			component := templ.Component(views.StreamItemView(it, rec.runID, live))
			if it.Index < appended {
				component = views.StreamItemOOB(it, rec.runID, live)
			} else {
				appended = it.Index + 1
			}
			payload, renderErr := renderComponent(r, component)
			if renderErr != nil {
				s.log.Error("render stream item failed", "error", renderErr)
				return
			}
			if err := writeSSE(w, controller, "item", eventID(lastSeq, appended), payload); err != nil {
				return
			}
		}
		lastSeq = now
		restored, restoredSeq := rec.restoredSince(lastRestored)
		restoredChanged := restoredSeq > lastRestored
		panesChanged := chrome.PanesStamp != 0 && chrome.PanesStamp != lastPanesStamp
		fingerprint := fmt.Sprintf("%+v", chrome.Status)
		statusChanged := fingerprint != lastStatus
		if statusChanged || panesChanged || restoredChanged {
			var payload []byte
			statusHTML, renderErr := renderComponent(r, views.RunStatus(chrome.Status, rec.runID))
			if renderErr != nil {
				s.log.Error("render status failed", "error", renderErr)
				return
			}
			payload = append(payload, statusHTML...)
			if statusChanged {
				header, headerErr := renderComponent(r, views.ConversationHeaderOOB(chrome))
				if headerErr != nil {
					s.log.Error("render conversation header failed", "error", headerErr)
					return
				}
				payload = append(payload, header...)
				summary, summaryErr := renderComponent(r, views.RunSummaryBlockOOB(chrome))
				if summaryErr != nil {
					s.log.Error("render run summary failed", "error", summaryErr)
					return
				}
				payload = append(payload, summary...)
			}
			overview, overviewErr := renderComponent(r, views.OverviewOOB(chrome))
			if overviewErr != nil {
				s.log.Error("render overview failed", "error", overviewErr)
				return
			}
			payload = append(payload, overview...)
			if panesChanged {
				lastPanesStamp = chrome.PanesStamp
				oob, oobErr := renderComponent(r, views.PanesOOB(chrome.Panes, rec.runID))
				if oobErr != nil {
					s.log.Error("render panes failed", "error", oobErr)
					return
				}
				payload = append(payload, oob...)
			}
			if restoredChanged {
				lastRestored = restoredSeq
				signal, signalErr := renderComponent(r, views.QueueRestoredOOB(restored, restoredSeq))
				if signalErr != nil {
					s.log.Error("render queue restored failed", "error", signalErr)
					return
				}
				payload = append(payload, signal...)
			}
			if err := writeSSE(w, controller, "status", eventID(lastSeq, appended), string(payload)); err != nil {
				return
			}
			lastStatus = fingerprint
		}
		if ended {
			if err := writeSSE(w, controller, "end", eventID(lastSeq, appended), "ended"); err != nil {
				s.log.Debug("stream end write failed", "error", err)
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

func streamCursor(r *http.Request) (uint64, int) {
	seq, err := strconv.ParseUint(r.URL.Query().Get("seq"), 10, 64)
	if err != nil {
		seq = 0
	}
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	if err != nil || n < 0 {
		n = 0
	}
	if resumedSeq, resumedN, ok := parseLastEventID(r.Header.Get("Last-Event-ID")); ok {
		return resumedSeq, resumedN
	}
	return seq, n
}

func parseLastEventID(value string) (uint64, int, bool) {
	parts := strings.SplitN(strings.TrimSpace(value), ".", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	seq, err := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil || n < 0 {
		return 0, 0, false
	}
	return seq, n, true
}

func eventID(seq uint64, appended int) string {
	return strconv.FormatUint(seq, 10) + "." + strconv.Itoa(appended)
}

func writeSSE(w io.Writer, controller *http.ResponseController, event, id, data string) error {
	var b []byte
	if event != "" {
		b = append(b, "event: "...)
		b = append(b, event...)
		b = append(b, '\n')
	}
	if id != "" {
		b = append(b, "id: "...)
		b = append(b, id...)
		b = append(b, '\n')
	}
	if data != "" {
		normalized := strings.ReplaceAll(data, "\r\n", "\n")
		for line := range strings.SplitSeq(normalized, "\n") {
			b = append(b, "data: "...)
			b = append(b, line...)
			b = append(b, '\n')
		}
	}
	b = append(b, '\n')
	if _, err := w.Write(b); err != nil {
		return err
	}
	return controller.Flush()
}

func writeHeartbeat(w io.Writer, controller *http.ResponseController) error {
	if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
		return err
	}
	return controller.Flush()
}

func renderComponent(r *http.Request, component templ.Component) (string, error) {
	var b bytes.Buffer
	if err := component.Render(r.Context(), &b); err != nil {
		return "", err
	}
	return b.String(), nil
}
