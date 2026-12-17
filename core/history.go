package core

import (
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// RunInfo says what a run was started for, so a frontend that did not start
// it can still name it.
type RunInfo struct {
	Text    string    `json:"text"`
	Cwd     string    `json:"cwd"`
	AddDirs []string  `json:"addDirs,omitempty"`
	Started time.Time `json:"started"`
}

// RunNotice tells that a run was started or is gone.
type RunNotice struct {
	Type  string `json:"type"`
	RunID string `json:"runId"`
}

const (
	RunStarted = "run_started"
	RunClosed  = "run_closed"
)

// WatchRuns tells of every run started or closed from now on.
func (c *Core) WatchRuns() *base.Subscription[RunNotice] {
	return c.notices.Subscribe()
}

func (r *Run) Info() RunInfo {
	return r.info
}

// Attach returns every event the run published so far and a subscription to
// the ones it publishes next, with none lost or repeated in between: what a
// frontend needs to draw a run it did not watch from the start.
func (r *Run) Attach() ([]Event, *Subscription) {
	r.histMu.Lock()
	defer r.histMu.Unlock()
	events := append([]Event(nil), r.history...)
	if r.stretch.Len() > 0 {
		events[len(events)-1].Data = agent.TextChunk{Content: acp.TextBlock(r.stretch.String())}
	}
	return events, r.bus.Subscribe()
}

// record keeps event for Attach. Text streamed in pieces is kept as one
// event per stretch, which replays the same; the stretch still growing is
// r.stretch, so adding a piece copies only the piece.
func (r *Run) record(event Event) {
	text, streamed := streamedText(event)
	if n := len(r.history); n > 0 && streamed && r.stretch.Len() > 0 {
		last := r.history[n-1]
		if last.Type == event.Type && last.SessionID == event.SessionID {
			r.stretch.WriteString(text)
			r.history[n-1].Seq = event.Seq
			return
		}
	}
	r.closeStretch()
	r.history = append(r.history, event)
	if streamed {
		r.stretch.WriteString(text)
	}
}

func (r *Run) closeStretch() {
	if r.stretch.Len() == 0 {
		return
	}
	r.history[len(r.history)-1].Data = agent.TextChunk{Content: acp.TextBlock(r.stretch.String())}
	r.stretch = strings.Builder{}
}

func streamedText(event Event) (string, bool) {
	if event.Type != string(agent.EventMessageChunk) && event.Type != string(agent.EventThoughtChunk) {
		return "", false
	}
	data, ok := event.Data.(agent.TextChunk)
	if !ok || data.Content.Type != "text" || data.Content.Text == "" {
		return "", false
	}
	return data.Content.Text, true
}
