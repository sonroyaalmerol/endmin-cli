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

	seq, _ := strconv.ParseUint(r.URL.Query().Get("seq"), 10, 64)
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	if err != nil || n < 0 {
		n = 0
	}
	lastSeq := seq
	lastStatus := ""
	sent := map[string]bool{}
	waiter, unregister := rec.wait()
	defer unregister()
	timer := time.NewTimer(sseHeartbeat)
	defer timer.Stop()

	for {
		items, status, ended, now := rec.snapshot(lastSeq)
		for _, it := range items {
			component := templ.Component(views.StreamItemView(it, rec.runID, !ended))
			if it.Index < n || sent[it.ID] {
				component = views.StreamItemOOB(it, rec.runID, !ended)
			} else {
				sent[it.ID] = true
			}
			payload, renderErr := renderComponent(r, component)
			if renderErr != nil {
				s.log.Error("render stream item failed", "error", renderErr)
				return
			}
			if err := writeSSE(w, controller, "item", payload); err != nil {
				return
			}
		}
		lastSeq = now
		fingerprint := fmt.Sprintf("%+v", status)
		if fingerprint != lastStatus {
			payload, renderErr := renderComponent(r, views.RunStatus(status, rec.runID))
			if renderErr != nil {
				s.log.Error("render status failed", "error", renderErr)
				return
			}
			if err := writeSSE(w, controller, "status", payload); err != nil {
				return
			}
			lastStatus = fingerprint
		}
		if ended {
			_ = writeSSE(w, controller, "end", "ended")
			return
		}
		select {
		case <-waiter:
		case <-timer.C:
			if err := writeSSE(w, controller, "", ""); err != nil {
				return
			}
			timer.Reset(sseHeartbeat)
			continue
		case <-r.Context().Done():
			return
		}
		select {
		case <-time.After(sseCoalesce):
		case <-r.Context().Done():
			return
		}
	}
}

func writeSSE(w io.Writer, controller *http.ResponseController, event, data string) error {
	var b strings.Builder
	if event != "" {
		b.WriteString("event: ")
		b.WriteString(event)
		b.WriteByte('\n')
	}
	if data != "" {
		normalized := strings.ReplaceAll(data, "\r\n", "\n")
		for _, line := range strings.Split(normalized, "\n") {
			b.WriteString("data: ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	b.WriteByte('\n')
	if _, err := io.WriteString(w, b.String()); err != nil {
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
