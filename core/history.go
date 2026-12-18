package core

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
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
	if len(r.stretch) > 0 {
		events[len(events)-1].Data = agent.TextChunk{Content: acp.TextBlock(string(r.stretch))}
	}
	return events, r.bus.SubscribeStream()
}

// record keeps event for Attach. Text streamed in pieces is kept as one
// event per stretch, which replays the same; the stretch still growing is
// r.stretch, so adding a piece copies only the piece.
func (r *Run) record(event Event) {
	text, streamed := streamedText(event)
	if n := len(r.history); n > 0 && streamed && len(r.stretch) > 0 {
		last := r.history[n-1]
		if last.Type == event.Type && last.SessionID == event.SessionID {
			r.stretch = append(r.stretch, text...)
			r.history[n-1].Seq = event.Seq
			return
		}
	}
	r.closeStretch()
	r.history = append(r.history, event)
	if streamed {
		r.stretch = append(r.stretch, text...)
	}
}

func (r *Run) closeStretch() {
	if len(r.stretch) == 0 {
		return
	}
	r.history[len(r.history)-1].Data = agent.TextChunk{Content: acp.TextBlock(string(r.stretch))}
	r.stretch = r.stretch[:0]
}

func streamedText(event Event) (string, bool) {
	if event.Type != string(agent.EventMessageChunk) && event.Type != string(agent.EventThoughtChunk) {
		return "", false
	}
	block, ok := textOf(event.Data)
	if !ok || block.Type != "text" || block.Text == "" {
		return "", false
	}
	return block.Text, true
}

// replayTextMax caps what a replayed worker step says: the whole of it is in
// the worker's own log, and a frontend that attaches late, or a run read back
// from disk, needs only the gist.
const replayTextMax = 1 << 10

// replayed is event as a run keeps it for Attach and on disk. A widget that
// still shows something is a live ticker and the next tick redraws it, so it
// is not kept.
func replayed(event Event) (Event, bool) {
	switch data := event.Data.(type) {
	case uiWidget:
		return event, len(data.Lines) == 0
	case worker.Activity:
		if (data.Kind == toolloop.LoopThinking || data.Kind == toolloop.LoopToolResult) && len(data.Text) > replayTextMax {
			cut := strings.LastIndexByte(data.Text[:replayTextMax], '\n')
			if cut <= 0 {
				cut = replayTextMax
				for cut > 0 && !utf8.RuneStart(data.Text[cut]) {
					cut--
				}
			}
			data.Text = data.Text[:cut] + "\n…"
			event.Data = data
		}
	}
	return event, true
}
