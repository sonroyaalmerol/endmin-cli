package runs

import (
	"errors"
	"log/slog"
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
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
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

// History holds what a run published for a client that attaches. A kept run
// replays its log, which is whole; the window only serves a run that is not
// kept.
type History struct {
	mu sync.Mutex
	eventWindow
	stretch    []byte
	seq        uint64
	lastActive time.Time
	log        *RunLog
	// seeded is the log a restored run was read from, until it opens its own.
	seeded    keptLog
	pending   []Event
	unkept    []Event
	metaDirty bool
}

type keptLog struct {
	agentDir string
	id       string
	size     int64
}

func (h *History) Attach(bus *pubsub.Bus[Event]) ([]Event, *pubsub.Subscription[Event]) {
	kept, tail, sub := h.attach(bus)
	return h.replay(kept, tail), sub
}

// Replay is everything the run published, as Attach hands it over.
func (h *History) Replay() []Event {
	kept, tail, _ := h.attach(nil)
	return h.replay(kept, tail)
}

func (h *History) replay(kept keptLog, tail []Event) []Event {
	if kept.id == "" {
		return tail
	}
	events, err := replayKept(kept, tail)
	if err != nil && h.logger() != nil {
		h.logger().Warn("core: replay a kept run", "run", kept.id, "error", err)
	}
	return events
}

// attach takes what is kept and what is not yet, with no flush between, and
// subscribes, when there is a bus, before any later event is published.
func (h *History) attach(bus *pubsub.Bus[Event]) (keptLog, []Event, *pubsub.Subscription[Event]) {
	for {
		h.mu.Lock()
		log := h.log
		h.mu.Unlock()
		if log != nil {
			log.mu.Lock()
		}
		h.mu.Lock()
		if h.log != log {
			h.mu.Unlock()
			if log != nil {
				log.mu.Unlock()
			}
			continue
		}
		var kept keptLog
		var tail []Event
		switch {
		case log != nil:
			kept = keptLog{agentDir: log.agentDir, id: log.id, size: log.size}
			tail = slices.Clone(h.pending)
		case h.seeded.id != "":
			kept = h.seeded
			tail = slices.Clone(h.unkept)
		default:
			tail = slices.Clone(h.events)
			if len(h.stretch) > 0 {
				tail[len(tail)-1].Data = agent.TextChunk{Content: acp.TextBlock(string(h.stretch))}
			}
		}
		var sub *pubsub.Subscription[Event]
		if bus != nil {
			sub = bus.SubscribeStream()
		}
		h.mu.Unlock()
		if log != nil {
			log.mu.Unlock()
		}
		return kept, tail, sub
	}
}

func (h *History) logger() *slog.Logger {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.log == nil {
		return nil
	}
	return h.log.logger
}

// replayKept reads a kept log up to size and follows it with tail, joining
// streamed text as live history does.
func replayKept(kept keptLog, tail []Event) (_ []Event, err error) {
	var whole History
	whole.whole = true
	streams, err := stream.Open(kept.agentDir)
	if err != nil {
		return tail, err
	}
	defer func() { err = errors.Join(err, streams.Close()) }()
	err = readEvents(streams, kept.id, kept.size, whole.recordLocked)
	for _, event := range tail {
		whole.recordLocked(event)
	}
	whole.closeStretchLocked()
	return whole.events, err
}

func (h *History) Publish(event Event, bus *pubsub.Bus[Event], keepUnkept bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	event.Seq = h.seq
	if kept, ok := replayed(event); ok {
		if h.log == nil && h.seeded.id == "" {
			h.recordLocked(kept)
		} else if startsActivity(kept.Type) {
			h.lastActive = kept.Time
		}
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
	h.seeded = keptLog{agentDir: read.AgentDir, id: read.ID, size: read.Size}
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
	h.seeded = keptLog{}
	h.eventWindow = eventWindow{}
	h.stretch = nil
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

func (h *History) requeue(log *RunLog, events []Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.log == log {
		h.pending = append(events, h.pending...)
	}
	h.metaDirty = true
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
	// whole keeps every event, for a replay that is handed over at once.
	whole bool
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

func (w *eventWindow) trim() {
	if w.whole {
		return
	}
	before := len(w.events)
	for len(w.events) > 1 && (len(w.events) > historyMaxEvents || w.bytes > historyMaxBytes) {
		w.bytes -= eventBytes(w.events[0])
		w.events[0] = Event{}
		w.events = w.events[1:]
	}
	if before-len(w.events) > len(w.events) {
		w.events = slices.Clone(w.events)
		w.storage = w.events[:cap(w.events)]
	}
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
