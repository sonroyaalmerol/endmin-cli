package portstest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
)

type NotifyCall struct {
	Level   string
	Message string
}

type StatusCall struct {
	Key  string
	Text string
}

type WidgetCall struct {
	Key   string
	Lines []string
}

type EditorCall struct {
	Title   string
	Content string
}

type SentMessage struct {
	Text string
	Opts ports.SendOpts
}

type Fake struct {
	mu sync.Mutex

	agentDir     string
	sessionID    string
	cwd          string
	idle         bool
	hasUI        bool
	model        *ports.Current
	lastStop     string
	allTools     []string
	activeTools  []string
	setModelFail bool

	Notifies       []NotifyCall
	Statuses       []StatusCall
	Widgets        []WidgetCall
	Editors        []EditorCall
	Entries        []ports.Entry
	Messages       []SentMessage
	SetModels      []ports.ModelRef
	ThinkingLevels []string
	ActiveToolsLog [][]string

	SelectFn     func(ctx context.Context, title string, options []string) (string, bool)
	EditorFn     func(ctx context.Context, title, content string)
	CompleteFn   func(ctx context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error)
	ClassifyFn   func(ctx context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error)
	FindFn       func(provider, id string) (ports.ModelRef, bool)
	InfoFn       func(provider, id string) (ports.ModelInfo, bool)
	SetModelFn   func(model ports.ModelRef) bool
	AvailableFn  func(ctx context.Context) ([]ports.Model, error)
	APIKeyFn     func(ctx context.Context, provider string) (string, error)
	NewSessionFn func(ctx context.Context, spec ports.NewSessionSpec) (bool, error)
	WaitIdleFn   func(ctx context.Context) error
	NowFn        func() time.Time
	NewIDFn      func() string
}

func New(agentDir, cwd string) *Fake {
	return &Fake{
		agentDir:    agentDir,
		sessionID:   randomUUID(),
		cwd:         cwd,
		idle:        true,
		hasUI:       true,
		allTools:    []string{"read", "bash", "edit", "write", "mwp_start", "mwp_control", "mwp_handoff", "agy_worker", "implement_worker"},
		activeTools: []string{"read", "bash", "edit", "write", "mwp_start", "agy_worker"},
	}
}

func (f *Fake) UI() ports.UI           { return f }
func (f *Fake) Session() ports.Session { return f }
func (f *Fake) Models() ports.Models   { return f }
func (f *Fake) Tools() ports.Tools     { return f }
func (f *Fake) Env() ports.Env         { return f }

func (f *Fake) SetAgentDir(dir string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentDir = dir
}

func (f *Fake) SetSessionID(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessionID = id
}

func (f *Fake) SetCwd(cwd string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cwd = cwd
}

func (f *Fake) SetIdle(idle bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idle = idle
}

func (f *Fake) SetHasUI(hasUI bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hasUI = hasUI
}

func (f *Fake) SetCurrentModel(cur *ports.Current) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cur == nil {
		f.model = nil
		return
	}
	cp := *cur
	f.model = &cp
}

func (f *Fake) SetLastAssistantStop(stop string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastStop = stop
}

func (f *Fake) SetAllTools(names []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allTools = slices.Clone(names)
}

func (f *Fake) SetModelRejected(rejected bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setModelFail = rejected
}

func (f *Fake) Notify(level, msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Notifies = append(f.Notifies, NotifyCall{Level: level, Message: msg})
}

func (f *Fake) SetStatus(key, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Statuses = append(f.Statuses, StatusCall{Key: key, Text: text})
}

func (f *Fake) SetWidget(key string, lines []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var cp []string
	if lines != nil {
		cp = slices.Clone(lines)
	}
	f.Widgets = append(f.Widgets, WidgetCall{Key: key, Lines: cp})
}

func (f *Fake) Select(ctx context.Context, title string, options []string) (string, bool) {
	f.mu.Lock()
	fn := f.SelectFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, title, slices.Clone(options))
	}
	return "", false
}

func (f *Fake) Editor(ctx context.Context, title, content string) {
	f.mu.Lock()
	f.Editors = append(f.Editors, EditorCall{Title: title, Content: content})
	fn := f.EditorFn
	f.mu.Unlock()
	if fn != nil {
		fn(ctx, title, content)
	}
}

func (f *Fake) HasUI() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hasUI
}

func (f *Fake) SessionID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessionID
}

func (f *Fake) Cwd() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cwd
}

func (f *Fake) IsIdle() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.idle
}

func (f *Fake) WaitForIdle(ctx context.Context) error {
	f.mu.Lock()
	fn := f.WaitIdleFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return ctx.Err()
}

func (f *Fake) CustomEntries(customType string) []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []json.RawMessage
	for _, e := range f.Entries {
		if e.Type == customType {
			out = append(out, slices.Clone(e.Data))
		}
	}
	return out
}

func (f *Fake) LastAssistantStop() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastStop
}

func (f *Fake) AppendEntry(customType string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = []byte("null")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Entries = append(f.Entries, ports.Entry{Type: customType, Data: raw})
}

func (f *Fake) SendUserMessage(text string, opts ports.SendOpts) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Messages = append(f.Messages, SentMessage{Text: text, Opts: opts})
}

func (f *Fake) NewSession(ctx context.Context, spec ports.NewSessionSpec) (bool, error) {
	f.mu.Lock()
	fn := f.NewSessionFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, spec)
	}
	nextID := f.NewID()
	f.SetSessionID(nextID)
	f.mu.Lock()
	f.Entries = slices.Clone(spec.Entries)
	f.mu.Unlock()
	if spec.Setup != nil {
		if err := spec.Setup(nextID); err != nil {
			return false, err
		}
	}
	if spec.Send != nil {
		f.SendUserMessage(spec.Send.Text, spec.Send.Opts)
	}
	return false, nil
}

func (f *Fake) Current() *ports.Current {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.model == nil {
		return nil
	}
	cp := *f.model
	return &cp
}

func (f *Fake) Find(provider, id string) (ports.ModelRef, bool) {
	f.mu.Lock()
	fn := f.FindFn
	f.mu.Unlock()
	if fn != nil {
		return fn(provider, id)
	}
	return ports.ModelRef{Provider: provider, ID: id}, true
}

func (f *Fake) Info(provider, id string) (ports.ModelInfo, bool) {
	f.mu.Lock()
	fn := f.InfoFn
	f.mu.Unlock()
	if fn != nil {
		return fn(provider, id)
	}
	return ports.ModelInfo{}, false
}

func (f *Fake) SetModel(model ports.ModelRef) bool {
	f.mu.Lock()
	fn := f.SetModelFn
	fail := f.setModelFail
	f.mu.Unlock()
	if fn != nil {
		ok := fn(model)
		if ok {
			f.mu.Lock()
			thinking := ""
			if f.model != nil {
				thinking = f.model.Thinking
			}
			f.model = &ports.Current{Provider: model.Provider, ID: model.ID, Thinking: thinking}
			f.SetModels = append(f.SetModels, model)
			f.mu.Unlock()
		}
		return ok
	}
	if fail {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	thinking := ""
	if f.model != nil {
		thinking = f.model.Thinking
	}
	f.model = &ports.Current{Provider: model.Provider, ID: model.ID, Thinking: thinking}
	f.SetModels = append(f.SetModels, model)
	return true
}

func (f *Fake) SetThinking(level string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ThinkingLevels = append(f.ThinkingLevels, level)
	if f.model != nil {
		f.model.Thinking = level
	}
}

func (f *Fake) APIKey(ctx context.Context, provider string) (string, error) {
	f.mu.Lock()
	fn := f.APIKeyFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, provider)
	}
	return "", nil
}

func (f *Fake) Available(ctx context.Context) ([]ports.Model, error) {
	f.mu.Lock()
	fn := f.AvailableFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return nil, nil
}

func (f *Fake) Complete(ctx context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
	f.mu.Lock()
	fn := f.CompleteFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return ports.CompleteResponse{}, fmt.Errorf("complete not scripted")
}

func (f *Fake) Classify(ctx context.Context, req ports.ClassifyRequest) (ports.ClassifyResult, error) {
	f.mu.Lock()
	fn := f.ClassifyFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return ports.ClassifyResult{}, fmt.Errorf("classify not scripted")
}

func (f *Fake) All() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.allTools)
}

func (f *Fake) Active() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.activeTools)
}

func (f *Fake) SetActive(names []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := slices.Clone(names)
	f.activeTools = cp
	f.ActiveToolsLog = append(f.ActiveToolsLog, slices.Clone(cp))
}

func (f *Fake) AgentDir() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.agentDir
}

func (f *Fake) Now() time.Time {
	f.mu.Lock()
	fn := f.NowFn
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (f *Fake) NewID() string {
	f.mu.Lock()
	fn := f.NewIDFn
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return randomUUID()
}

func randomUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
