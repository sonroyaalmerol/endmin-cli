package spec

import (
	"context"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	LevelInfo    = "info"
	LevelWarning = "warning"
	LevelError   = "error"
)

type ModelRef struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

func (m ModelRef) Key() string {
	if m.Provider == "" {
		return m.ID
	}
	return m.Provider + "/" + m.ID
}

// Doer sends HTTP requests, as *http.Client does.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

type Model struct {
	Provider     string `json:"provider"`
	ID           string `json:"id"`
	Name         string `json:"name,omitempty"`
	ProviderName string `json:"providerName,omitempty"`
	// Efforts are the effort levels the model runs at, when its provider
	// lists each level as its own model id, as agy does.
	Efforts []string `json:"efforts,omitempty"`
}

// Matches reports whether id names this model, either directly or as one of
// its effort variants, such as gemini-4-neon-high or gemini-4-neon:high for
// gemini-4-neon.
func (m Model) Matches(id string) bool {
	id, _ = SplitEffort(id)
	if id == m.ID {
		return true
	}
	base, effort := SplitAgyEffort(id)
	return effort != "" && base == m.ID && slices.Contains(m.Efforts, effort)
}

func (m Model) Ref() ModelRef {
	return ModelRef{Provider: m.Provider, ID: m.ID}
}

func (m Model) Key() string {
	return m.Ref().Key()
}

func Keys(models []Model) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.Key())
	}
	return out
}

type Current struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
	Thinking string `json:"thinking,omitempty"`
}

func (c Current) Ref() ModelRef {
	return ModelRef{Provider: c.Provider, ID: c.ID}
}

func (c Current) Key() string {
	return c.Ref().Key()
}

// ModelKey is the key of the model in use, such as zai/glm-5.4. What a session
// runs on is filed under the driver's provider, with the whole key as its id.
func (c *Current) ModelKey() string {
	switch {
	case c == nil || c.ID == "":
		return ""
	case strings.Contains(c.ID, "/"):
		return c.ID
	}
	return c.Key()
}

type Marker struct {
	ID    string `json:"id"`
	Stage int    `json:"stage"`
	// Workflow names the workflow of the run; empty for coding.
	Workflow string   `json:"workflow,omitempty"`
	Primary  *Current `json:"primary,omitempty"`
}

type SendOpts struct {
	ExpandTemplates bool   `json:"expandPromptTemplates,omitempty"`
	DeliverAs       string `json:"deliverAs,omitempty"`
}

type Entry struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type SendSpec struct {
	Text string   `json:"text"`
	Opts SendOpts `json:"opts"`
}

type NewSessionSpec struct {
	Entries  []Entry
	Setup    func(sessionID string) error
	Send     *SendSpec
	ResumeID string
}

type Message struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	Timestamp int64  `json:"timestamp"`
}

type CompleteRequest struct {
	Model          ModelRef        `json:"model"`
	SystemPrompt   prompt.Text     `json:"systemPrompt"`
	Messages       []Message       `json:"messages"`
	MaxTokens      int             `json:"maxTokens,omitempty"`
	Reasoning      string          `json:"reasoning,omitempty"`
	CacheRetention string          `json:"cacheRetention,omitempty"`
	SessionID      string          `json:"sessionId,omitempty"`
	ResponseFormat *ResponseFormat `json:"responseFormat,omitempty"`
	Tools          []ToolSpec      `json:"tools,omitempty"`
	ToolChoice     *ToolChoice     `json:"toolChoice,omitempty"`
}

type ResponseFormat struct {
	Type   string          `json:"type"`
	Name   string          `json:"name,omitempty"`
	Schema json.RawMessage `json:"schema,omitempty"`
	Strict bool            `json:"strict,omitempty"`
}

type ToolSpec struct {
	Name        string          `json:"name"`
	Description prompt.Text     `json:"description,omitzero"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type ToolChoice struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

type ToolCall struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type CompleteResponse struct {
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage,omitempty"`
	Content      []ContentBlock  `json:"content,omitempty"`
	ToolCalls    []ToolCall      `json:"toolCalls,omitempty"`
	Usage        json.RawMessage `json:"usage,omitempty"`
}

type UI interface {
	Notify(level, msg string)
	SetStatus(key, text string)
	SetWidget(key string, lines []string)
	Select(ctx context.Context, title string, options []string) (string, bool)
	Editor(ctx context.Context, title, content string)
	HasUI() bool
}

type Session interface {
	SessionID() string
	Cwd() string
	AddDirs() []string
	IsIdle() bool
	WaitForIdle(ctx context.Context) error
	CustomEntries(customType string) []json.RawMessage
	LastAssistantStop() string
	AppendEntry(customType string, data any)
	SendUserMessage(text string, opts SendOpts)
	// DropSteering forgets the harness's own queued steering; what the user
	// typed stays.
	DropSteering()
	NewSession(ctx context.Context, spec NewSessionSpec) (cancelled bool, err error)
}

type Models interface {
	Current() *Current
	Find(provider, id string) (ModelRef, bool)
	SetModel(model ModelRef) bool
	SetThinking(level string)
	APIKey(ctx context.Context, provider string) (string, error)
	Available(ctx context.Context) ([]Model, error)
	Complete(ctx context.Context, req CompleteRequest) (CompleteResponse, error)
}

// ModelInfo is the published accounting of one model. The cost fields are USD
// per one million tokens; cache writes are usually dearer than a cache read and
// cheaper than a fresh prompt, so they carry their own rate.
type ModelInfo struct {
	CostIn        float64 `json:"costIn"`
	CostOut       float64 `json:"costOut"`
	CacheRead     float64 `json:"cacheRead"`
	CacheWrite    float64 `json:"cacheWrite"`
	CacheWrite5m  float64 `json:"cacheWrite5m,omitempty"`
	CacheWrite1h  float64 `json:"cacheWrite1h,omitempty"`
	ContextWindow int     `json:"contextWindow"`
	MaxTokens     int     `json:"maxTokens"`
}

// CostBreakdown is the USD cost of one completion split into the components
// billing reports, so callers can attribute spend to cache reads, cache writes
// and output separately.
type CostBreakdown struct {
	UncachedInput float64
	CacheRead     float64
	CacheWrite    float64
	Output        float64
	Total         float64
	CacheSavings  float64
}

// EstimateCost returns the USD cost of one completion. prompt is the total
// prompt size — the same number llm.Usage.PromptTokens reports — so the cached
// share is subtracted before the uncached remainder is billed at CostIn. A
// CacheWrite of zero falls back to the CostIn rate because the provider did
// not publish a distinct price for writing the cache.
func (m ModelInfo) EstimateCost(prompt, completion, cacheRead, cacheWrite int64) float64 {
	return m.EstimateCostBreakdown(prompt, completion, cacheRead, cacheWrite, 0, 0).Total
}

// EstimateCostBreakdown returns the USD cost of one completion split by
// component. cacheWrite is the total cache-write count and may include the
// tier counts cacheWrite5m and cacheWrite1h; any write beyond the tier counts
// is billed at the untiered CacheWrite rate. A zero tier or write rate falls
// back to CacheWrite, then to CostIn.
func (m ModelInfo) EstimateCostBreakdown(prompt, completion, cacheRead, cacheWrite, cacheWrite5m, cacheWrite1h int64) CostBreakdown {
	prompt = max(prompt, 0)
	completion = max(completion, 0)
	cacheRead = min(max(cacheRead, 0), prompt)
	rem := prompt - cacheRead
	cacheWrite5m = min(max(cacheWrite5m, 0), rem)
	cacheWrite1h = min(max(cacheWrite1h, 0), rem-cacheWrite5m)
	writeTotal := min(max(cacheWrite, 0), rem)
	untieredWrite := max(writeTotal-cacheWrite5m-cacheWrite1h, 0)
	uncached := max(rem-cacheWrite5m-cacheWrite1h-untieredWrite, 0)

	writeRate := m.CacheWrite
	if writeRate <= 0 {
		writeRate = m.CostIn
	}
	write5mRate := m.CacheWrite5m
	if write5mRate <= 0 {
		write5mRate = writeRate
	}
	write1hRate := m.CacheWrite1h
	if write1hRate <= 0 {
		write1hRate = writeRate
	}

	const perMillion = 1_000_000.0
	b := CostBreakdown{
		UncachedInput: float64(uncached) * m.CostIn / perMillion,
		CacheRead:     float64(cacheRead) * m.CacheRead / perMillion,
		CacheWrite: (float64(cacheWrite5m)*write5mRate +
			float64(cacheWrite1h)*write1hRate +
			float64(untieredWrite)*writeRate) / perMillion,
		Output: float64(completion) * m.CostOut / perMillion,
	}
	b.Total = b.UncachedInput + b.CacheRead + b.CacheWrite + b.Output
	b.CacheSavings = max(float64(cacheRead)*(m.CostIn-m.CacheRead)/perMillion, 0)
	return b
}

type ModelInfoer interface {
	Info(provider, id string) (ModelInfo, bool)
}

type ClassifierQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria"`
}

type ClassifyRequest struct {
	Model     ModelRef                      `json:"model"`
	State     map[string]any                `json:"state"`
	Questions map[string]ClassifierQuestion `json:"questions"`
}

type ClassifierAnswer struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Confidence    float64            `json:"confidence,omitempty"`
	Probability   float64            `json:"probability,omitempty"`
	Score         float64            `json:"score,omitempty"`
}

type ClassifyResult struct {
	Answers      map[string]ClassifierAnswer `json:"answers"`
	StopReason   string                      `json:"stopReason"`
	ErrorMessage string                      `json:"errorMessage,omitempty"`
}

type Tools interface {
	All() []string
	Active() []string
	SetActive(names []string)
}

type Env interface {
	AgentDir() string
	Now() time.Time
	NewID() string
}

type Host interface {
	UI
	Session
	Models
	Tools
	Env
}
