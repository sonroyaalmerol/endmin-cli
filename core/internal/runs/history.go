package runs

import (
	"slices"
	"strings"
	"sync"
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
	replayTextMax    = 1 << 10
	stretchOwnCap    = 64 << 10
)

const EventUserMessage agent.EventType = "user_message"

type RunInfo struct {
	Text    string    `json:"text"`
	Cwd     string    `json:"cwd"`
	AddDirs []string  `json:"addDirs,omitempty"`
	Started time.Time `json:"started"`
}

type RunNotice struct {
	Type  string `json:"type"`
	RunID string `json:"runId"`
}

const (
	RunStarted = "run_started"
	RunClosed  = "run_closed"
)

type Event struct {
	RunID     string    `json:"runId"`
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      any       `json:"data,omitempty"`
	Seq       uint64    `json:"seq,omitempty"`
}

type ImageData struct {
	MediaType string `json:"mediaType"`
	Data      string `json:"data"`
}

type ToolImagesData struct {
	Tool   string      `json:"tool"`
	Images []ImageData `json:"images"`
}

type UserImagesData struct {
	Images []ImageData `json:"images"`
}

type Widget struct {
	Key   string   `json:"key"`
	Lines []string `json:"lines"`
}

type History struct {
	mu sync.Mutex
	eventWindow
	stretch    []byte
	seq        uint64
	lastActive time.Time
	log        *RunLog
	pending    []Event
	unkept     []Event
	metaDirty  bool
}

func (h *History) Attach(bus *pubsub.Bus[Event]) ([]Event, *pubsub.Subscription[Event]) {
	h.mu.Lock()
	defer h.mu.Unlock()
	events := append([]Event(nil), h.events...)
	if len(h.stretch) > 0 {
		events[len(events)-1].Data = agent.TextChunk{Content: acp.TextBlock(string(h.stretch))}
	}
	return events, bus.SubscribeStream()
}

func (h *History) Publish(event Event, bus *pubsub.Bus[Event], keepUnkept bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	event.Seq = h.seq
	if kept, ok := replayed(event); ok {
		h.recordLocked(kept)
		if h.log != nil {
			h.pending = append(h.pending, kept)
		} else if keepUnkept {
			h.unkept = append(h.unkept, kept)
		}
	}
	bus.Publish(event)
}

func (h *History) LastActive(started time.Time) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.lastActive.IsZero() {
		return h.lastActive
	}
	return started
}

func (h *History) Seed(read HistoryRead) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if read.Seq > h.seq {
		h.seq = read.Seq
	}
	for _, event := range read.Events {
		h.recordLocked(event)
	}
	if !read.LastActive.IsZero() {
		h.lastActive = read.LastActive
	}
}

func (h *History) StartLog(log *RunLog) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending = h.unkept
	h.unkept = nil
	h.log = log
	h.metaDirty = true
}

func (h *History) CurrentLog() *RunLog {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.log
}

func (h *History) MarkMetaDirty() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.metaDirty = true
}

func (h *History) MetaDirty() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.metaDirty
}

func (h *History) takePending(log *RunLog) ([]Event, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var events []Event
	if h.log == log {
		events = h.pending
		h.pending = nil
	}
	return events, h.metaDirty
}

func (h *History) clearMetaDirty() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.metaDirty = false
}

func (h *History) record(event Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(event)
}

func (h *History) recordLocked(event Event) {
	if startsActivity(event.Type) {
		h.lastActive = event.Time
	}
	text, streamed := streamedText(event)
	if n := len(h.events); n > 0 && streamed {
		last := h.events[n-1]
		if first, ok := streamedText(last); ok && last.Type == event.Type && last.SessionID == event.SessionID {
			if len(h.stretch) == 0 {
				h.stretch = append(h.stretch, first...)
			}
			h.stretch = append(h.stretch, text...)
			h.bytes += len(text)
			h.events[n-1].Seq = event.Seq
			h.trim()
			return
		}
	}
	h.closeStretchLocked()
	if _, typed := event.Data.(agent.TextChunk); streamed && !typed {
		event.Data = agent.TextChunk{Content: acp.TextBlock(text)}
	}
	h.push(event)
}

func (h *History) closeStretchLocked() {
	if len(h.stretch) == 0 {
		return
	}
	n := len(h.events)
	last := h.events[n-1]
	before := eventBytes(last)
	first, _ := streamedText(last)
	var text string
	if cap(h.stretch) > stretchOwnCap {
		text = borrow.Own(h.stretch)
		h.stretch = nil
	} else {
		text = string(h.stretch)
		h.stretch = h.stretch[:0]
	}
	last.Data = agent.TextChunk{Content: acp.TextBlock(text)}
	h.events[n-1] = last
	h.bytes += eventBytes(last) - before - (len(text) - len(first))
}

func startsActivity(kind string) bool {
	switch agent.EventType(kind) {
	case agent.EventTurnStart, agent.EventTurnEnd, EventUserMessage:
		return true
	}
	return false
}

// eventWindow keeps a contiguous, chronological slice for replay. Eviction
// advances the slice and clears references. Reuse the prefix in batches so
// each new event in a long run doesn't move the entire retained history.
type eventWindow struct {
	events  []Event
	storage []Event
	bytes   int
	// settled is how many of the oldest events hold no progress, so a sweep
	// starts after them.
	settled int
	drop    []bool
}

func (w *eventWindow) push(event Event) {
	if len(w.events) == cap(w.events) {
		if n := len(w.events); cap(w.storage) > n {
			copy(w.storage, w.events)
			clear(w.storage[n:])
			w.events = w.storage[:n]
		} else {
			// Reserve a pair for the first message and its reply.
			w.events = slices.Grow(w.events, 2)
			w.storage = w.events[:cap(w.events)]
		}
	}
	w.events = append(w.events, event)
	w.bytes += eventBytes(event)
	w.trim()
}

func (w *eventWindow) over() bool {
	return len(w.events) > historyMaxEvents || w.bytes > historyMaxBytes
}

func (w *eventWindow) trim() {
	before := len(w.events)
	if w.over() {
		w.sweep()
	}
	for len(w.events) > 1 && w.over() {
		w.bytes -= eventBytes(w.events[0])
		w.events[0] = Event{}
		w.events = w.events[1:]
		w.settled = max(w.settled-1, 0)
	}
	if before-len(w.events) > len(w.events) {
		w.events = slices.Clone(w.events)
		w.storage = w.events[:cap(w.events)]
	}
}

// snapshots are events that each tell a whole state, so a later one makes
// the earlier ones moot.
var snapshots = [...]string{"session_status", "usage", "cache_state", "queue_update"}

// sweep drops the progress of finished steps, and snapshots a later one
// replaces, from all but the newest quarter of the window, so that a
// tool-heavy run evicts them before it evicts what was said.
func (w *eventWindow) sweep() {
	end := len(w.events) - len(w.events)/4
	if end-w.settled <= len(w.events)/8 {
		return
	}
	var later [len(snapshots)]bool
	for _, event := range w.events[end:] {
		if i := slices.Index(snapshots[:], event.Type); i >= 0 {
			later[i] = true
		}
	}
	w.drop = slices.Grow(w.drop[:0], end-w.settled)[:end-w.settled]
	drop := w.drop
	for i := end - 1; i >= w.settled; i-- {
		event := w.events[i]
		if j := slices.Index(snapshots[:], event.Type); j >= 0 {
			drop[i-w.settled] = later[j]
			later[j] = true
			continue
		}
		drop[i-w.settled] = progress(event)
	}
	kept := w.events[:w.settled]
	for i, event := range w.events[w.settled:end] {
		if drop[i] {
			w.bytes -= eventBytes(event)
			continue
		}
		kept = append(kept, event)
	}
	tail := copy(w.events[len(kept):], w.events[end:])
	clear(w.events[len(kept)+tail:])
	w.events = w.events[:len(kept)+tail]
	w.settled = len(kept)
}

// progress is an event that only shows a step underway: a worker's tool
// call, or a tool call not yet finished. Its outcome comes in a later event.
func progress(event Event) bool {
	switch event.Type {
	case "worker_activity":
		switch data := event.Data.(type) {
		case worker.Activity:
			return !data.Done
		case cbor.Raw:
			done, _, ok := storedState(data)
			return ok && !done
		}
	case string(agent.EventToolCallUpdate):
		var status string
		switch data := event.Data.(type) {
		case acp.ToolCallUpdate:
			status = data.Status
		case cbor.Raw:
			_, status, _ = storedState(data)
		}
		return status == acp.ToolStatusPending || status == acp.ToolStatusInProgress
	}
	return false
}

// storedState reads whether a stored event's step is done, and its status.
func storedState(data cbor.Raw) (done bool, status string, ok bool) {
	var state struct {
		Done   bool   `json:"done"`
		Status string `json:"status"`
	}
	if cbor.Unmarshal(data, &state) != nil {
		return false, "", false
	}
	return state.Done, state.Status, true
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
	case Widget:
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
	block, ok := textOf(event)
	if !ok || block.Type != "text" || block.Text == "" {
		return "", false
	}
	return block.Text, true
}

func replayed(event Event) (Event, bool) {
	switch data := event.Data.(type) {
	case Widget:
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

func textOf(event Event) (acp.ContentBlock, bool) {
	switch value := event.Data.(type) {
	case agent.TextChunk:
		return value.Content, true
	case cbor.Raw:
		var chunk agent.TextChunk
		if cbor.Unmarshal(value, &chunk) != nil {
			return acp.ContentBlock{}, false
		}
		return chunk.Content, true
	}
	return acp.ContentBlock{}, false
}
