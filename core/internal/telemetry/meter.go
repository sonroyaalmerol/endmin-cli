package telemetry

import (
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
)

// Usage is what the session's model has read and written.
type Usage struct {
	// Context is how many tokens the last request held, of Window.
	Context int64 `json:"context,omitempty"`
	Window  int64 `json:"window,omitempty"`
	// Input and Output add up the session.
	Input  int64 `json:"input,omitempty"`
	Output int64 `json:"output,omitempty"`
	// Estimated is set while part of it is counted from the text streamed
	// since the agent last reported real numbers.
	Estimated bool `json:"estimated,omitempty"`
}

// Cache is the provider's prompt cache for the session.
type Cache struct {
	// ExpiresAt is when it is likely gone; zero when nothing says there is
	// one.
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	// Cold is set once it likely expired while the session was idle: the next
	// request pays to write the whole prompt again.
	Cold bool `json:"cold,omitempty"`
}

// Meter keeps usage and cache for a session.
type Meter struct {
	mu sync.Mutex
	// real is what the agent reported, but for the window, which belongs to
	// the model: windows are those agents reported, by model, for models the
	// settings and models.dev do not know. wrote and read are bytes streamed
	// since.
	real        Usage
	windows     map[string]int64
	wrote, read int64
	// reported says the turn sent usage of its own, so that the sum at its
	// end is not counted twice.
	reported bool
	expires  time.Time
	ttl      time.Duration
}

// observe takes in an agent event of model, and says whether the status
// changed.
func (m *Meter) Observe(event agent.Event, model string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch event.Type {
	case agent.EventMessageChunk, agent.EventThoughtChunk:
		chunk, ok := event.Data.(agent.TextChunk)
		if !ok {
			return false
		}
		m.wrote += int64(len(chunk.Content.Text))
		m.warm(now)
		return true
	case agent.EventToolCall, agent.EventToolCallUpdate:
		call, ok := event.Data.(acp.ToolCallUpdate)
		if !ok {
			return false
		}
		m.wrote += int64(len(call.RawInput))
		m.read += int64(len(call.RawOutput))
		for _, c := range call.Content {
			if c.Content != nil {
				m.read += int64(len(c.Content.Text))
			}
			m.read += int64(len(c.NewText))
		}
		m.warm(now)
		return true
	case agent.EventUsage:
		usage, ok := event.Data.(acp.UsageUpdate)
		if !ok {
			return false
		}
		if usage.Used > 0 {
			m.real.Context = usage.Used
		}
		if usage.Size > 0 && model != "" {
			if m.windows == nil {
				m.windows = map[string]int64{}
			}
			m.windows[model] = usage.Size
		}
		if usage.Meta != nil {
			m.real.Input += usage.Meta.PromptTokens
			m.real.Output += usage.Meta.CompletionTokens
		}
		m.wrote, m.read, m.reported = 0, 0, true
		return true
	case agent.EventCacheState:
		state, ok := event.Data.(agent.CacheState)
		if !ok || state.ExpiresAt <= 0 {
			return false
		}
		m.expires = time.UnixMilli(state.ExpiresAt)
		if ttl := m.expires.Sub(now); ttl > 0 {
			m.ttl = ttl
		}
		return true
	case agent.EventTurnEnd:
		end, ok := event.Data.(agent.TurnEnd)
		if ok && end.Usage != nil && !m.reported {
			// agy sums the turn's requests: real numbers for what was only
			// estimated while it ran.
			m.real.Input += end.Usage.InputTokens
			m.real.Output += end.Usage.OutputTokens + end.Usage.ThoughtTokens
			if end.Usage.InputTokens > 0 {
				m.wrote, m.read = 0, 0
			}
		}
		m.reported = false
		return true
	case agent.EventTurnStart:
		m.reported = false
		return true
	}
	return false
}

// warm moves the expiry on: a model that streams has just sent a request,
// which keeps the cache.
func (m *Meter) warm(now time.Time) {
	if m.ttl > 0 {
		m.expires = now.Add(m.ttl)
	}
}

// status is usage and cache as they are now.
func (m *Meter) Status(busy bool, now time.Time) (Usage, Cache) {
	m.mu.Lock()
	defer m.mu.Unlock()
	usage := m.real
	if extra := (m.wrote + m.read) / contextbudget.BytesPerToken; extra > 0 {
		usage.Context += extra
		usage.Output += m.wrote / contextbudget.BytesPerToken
		usage.Estimated = true
	}
	cache := Cache{ExpiresAt: m.expires}
	// A turn in hand keeps the cache or writes it again; only idle time
	// lets it go.
	cache.Cold = !busy && !m.expires.IsZero() && !now.Before(m.expires)
	return usage, cache
}

// reportedWindow is the window an agent last reported for model.
func (m *Meter) ReportedWindow(model string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.windows[model]
}

func (m *Meter) Expiry() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.expires
}
