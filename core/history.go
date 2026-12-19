package core

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	historyMaxEvents = 2000
	historyMaxBytes  = 4 << 20
	eventBaseBytes   = 64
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
func (c *Core) WatchRuns() *pubsub.Subscription[RunNotice] {
	return c.notices.Subscribe()
}

func (r *Run) Info() RunInfo {
	return r.info
}

// Attach returns the recent tail of events the run published, kept within the
// in-memory history budget, and a subscription to the ones it publishes next,
// with none lost or repeated in between: what a frontend needs to draw a run
// it did not watch from the start.
func (r *Run) Attach() ([]Event, *pubsub.Subscription[Event]) {
	r.histMu.Lock()
	defer r.histMu.Unlock()
	events := append([]Event(nil), r.history...)
	if len(r.stretch) > 0 {
		events[len(events)-1].Data = agent.TextChunk{Content: acp.TextBlock(string(r.stretch))}
	}
	return events, r.bus.SubscribeStream()
}

// record keeps event in the run's in-memory history tail for Attach and drops
// the oldest events past the memory budget. Text streamed in pieces is kept
// as one event per stretch, which replays the same; the stretch still growing
// is r.stretch, so adding a piece copies only the piece.
func (r *Run) record(event Event) {
	if startsActivity(event.Type) {
		r.lastActive = event.Time
	}
	text, streamed := streamedText(event)
	if n := len(r.history); n > 0 && streamed {
		last := r.history[n-1]
		if first, ok := streamedText(last); ok && last.Type == event.Type && last.SessionID == event.SessionID {
			// A single chunk already owns its text. Start copying only when
			// another chunk arrives for the same message.
			if len(r.stretch) == 0 {
				r.stretch = append(r.stretch, first...)
			}
			r.stretch = append(r.stretch, text...)
			r.historyBytes += len(text)
			r.history[n-1].Seq = event.Seq
			r.trimHistory()
			return
		}
	}
	r.closeStretch()
	if _, typed := event.Data.(agent.TextChunk); streamed && !typed {
		event.Data = agent.TextChunk{Content: acp.TextBlock(text)}
	}
	r.history = append(r.history, event)
	r.historyBytes += eventBytes(event)
	r.trimHistory()
}

func (r *Run) trimHistory() {
	r.history = trimEvents(r.history, &r.historyBytes)
}

func (r *Run) closeStretch() {
	if len(r.stretch) == 0 {
		return
	}
	n := len(r.history)
	last := r.history[n-1]
	before := eventBytes(last)
	first, _ := streamedText(last)
	// Transfer large buffers to history so the run does not retain a
	// second copy after the message ends.
	var text string
	if cap(r.stretch) > 64<<10 {
		text = borrow.Own(r.stretch)
		r.stretch = nil
	} else {
		text = string(r.stretch)
		r.stretch = r.stretch[:0]
	}
	last.Data = agent.TextChunk{Content: acp.TextBlock(text)}
	r.history[n-1] = last
	r.historyBytes += eventBytes(last) - before - (len(text) - len(first))
}

func startsActivity(kind string) bool {
	switch agent.EventType(kind) {
	case agent.EventTurnStart, agent.EventTurnEnd, EventUserMessage:
		return true
	}
	return false
}

func trimEvents(events []Event, bytes *int) []Event {
	drop := 0
	for len(events)-drop > 1 && (len(events)-drop > historyMaxEvents || *bytes > historyMaxBytes) {
		*bytes -= eventBytes(events[drop])
		events[drop] = Event{}
		drop++
	}
	if drop == 0 {
		return events
	}
	live := len(events) - drop
	if drop > live {
		return append([]Event(nil), events[drop:]...)
	}
	copy(events, events[drop:])
	clear(events[live:])
	return events[:live]
}

func eventBytes(event Event) int {
	n := eventBaseBytes + len(event.Type) + len(event.SessionID)
	switch data := event.Data.(type) {
	case acp.ToolCallUpdate:
		n += toolCallBytes(data)
	case agent.TextChunk:
		n += contentBlockBytes(data.Content)
	case worker.Activity:
		n += len(data.Worker) + len(data.Label) + len(data.Model) + len(data.Summary)
		n += len(data.Kind) + len(data.ID) + len(data.Name) + len(data.Text)
	case uiWidget:
		n += len(data.Key)
		for _, line := range data.Lines {
			n += len(line)
		}
	case cbor.Raw:
		n += len(data)
	case ToolImagesData:
		n += len(data.Tool) + imageBytes(data.Images)
	case UserImagesData:
		n += imageBytes(data.Images)
	}
	return n
}

func imageBytes(images []ImageData) int {
	n := 0
	for _, img := range images {
		n += len(img.MediaType) + len(img.Data)
	}
	return n
}

func toolCallBytes(call acp.ToolCallUpdate) int {
	n := len(call.ToolCallID) + len(call.Title) + len(call.Name) + len(call.Kind) + len(call.Status)
	n += len(call.RawInput) + len(call.RawOutput)
	for _, content := range call.Content {
		n += len(content.Type) + len(content.Path) + len(content.NewText)
		if content.OldText != nil {
			n += len(*content.OldText)
		}
		if content.Content != nil {
			n += contentBlockBytes(*content.Content)
		}
	}
	for _, loc := range call.Locations {
		n += len(loc.Path)
	}
	return n
}

func contentBlockBytes(block acp.ContentBlock) int {
	n := len(block.Type) + len(block.Text) + len(block.Data) + len(block.MimeType) + len(block.URI) + len(block.Name)
	if block.Resource != nil {
		n += len(block.Resource.URI) + len(block.Resource.MimeType) + len(block.Resource.Text) + len(block.Resource.Blob)
	}
	return n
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
