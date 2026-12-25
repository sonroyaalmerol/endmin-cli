package testkit

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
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
	Opts specpkg.SendOpts
}

type FakePorts struct {
	mu sync.Mutex

	agentDir     string
	sessionID    string
	cwd          string
	addDirs      []string
	idle         bool
	hasUI        bool
	model        *specpkg.Current
	lastStop     string
	allTools     []string
	activeTools  []string
	setModelFail bool

	Notifies       []NotifyCall
	Statuses       []StatusCall
	Widgets        []WidgetCall
	Editors        []EditorCall
	Entries        []specpkg.Entry
	Messages       []SentMessage
	SetModels      []specpkg.ModelRef
	ThinkingLevels []string
	ActiveToolsLog [][]string
	// SteeringDrops counts DropSteering calls.
	SteeringDrops int

	SelectFn     func(ctx context.Context, title string, options []string) (string, bool)
	EditorFn     func(ctx context.Context, title, content string)
	CompleteFn   func(ctx context.Context, req specpkg.CompleteRequest) (specpkg.CompleteResponse, error)
	ClassifyFn   func(ctx context.Context, req specpkg.ClassifyRequest) (specpkg.ClassifyResult, error)
	FindFn       func(provider, id string) (specpkg.ModelRef, bool)
	InfoFn       func(provider, id string) (specpkg.ModelInfo, bool)
	SetModelFn   func(model specpkg.ModelRef) bool
	AvailableFn  func(ctx context.Context) ([]specpkg.Model, error)
	APIKeyFn     func(ctx context.Context, provider string) (string, error)
	NewSessionFn func(ctx context.Context, spec specpkg.NewSessionSpec) (bool, error)
	WaitIdleFn   func(ctx context.Context) error
	NowFn        func() time.Time
	NewIDFn      func() string
}

func NewFakePorts(agentDir, cwd string) *FakePorts {
	return &FakePorts{
		agentDir:    agentDir,
		sessionID:   randomUUID(),
		cwd:         cwd,
		idle:        true,
		hasUI:       true,
		allTools:    []string{"read", "run_program", "edit", "write", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker"},
		activeTools: []string{"read", "run_program", "edit", "write", "discover_worker"},
	}
}

func (f *FakePorts) SetAgentDir(dir string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentDir = dir
}

func (f *FakePorts) SetSessionID(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessionID = id
}

func (f *FakePorts) SetCwd(cwd string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cwd = cwd
}

func (f *FakePorts) SetAddDirs(dirs []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addDirs = slices.Clone(dirs)
}

func (f *FakePorts) SetIdle(idle bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idle = idle
}

func (f *FakePorts) SetHasUI(hasUI bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hasUI = hasUI
}

func (f *FakePorts) SetCurrentModel(cur *specpkg.Current) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cur == nil {
		f.model = nil
		return
	}
	cp := *cur
	f.model = &cp
}

func (f *FakePorts) SetLastAssistantStop(stop string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastStop = stop
}

func (f *FakePorts) SetAllTools(names []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allTools = slices.Clone(names)
}

func (f *FakePorts) SetModelRejected(rejected bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setModelFail = rejected
}

func (f *FakePorts) Notify(level, msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Notifies = append(f.Notifies, NotifyCall{Level: level, Message: msg})
}

func (f *FakePorts) SetStatus(key, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Statuses = append(f.Statuses, StatusCall{Key: key, Text: text})
}

func (f *FakePorts) SetWidget(key string, lines []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var cp []string
	if lines != nil {
		cp = slices.Clone(lines)
	}
	f.Widgets = append(f.Widgets, WidgetCall{Key: key, Lines: cp})
}

func (f *FakePorts) Select(ctx context.Context, title string, options []string) (string, bool) {
	f.mu.Lock()
	fn := f.SelectFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, title, slices.Clone(options))
	}
	return "", false
}

func (f *FakePorts) Editor(ctx context.Context, title, content string) {
	f.mu.Lock()
	f.Editors = append(f.Editors, EditorCall{Title: title, Content: content})
	fn := f.EditorFn
	f.mu.Unlock()
	if fn != nil {
		fn(ctx, title, content)
	}
}

func (f *FakePorts) HasUI() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hasUI
}

func (f *FakePorts) SessionID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessionID
}

func (f *FakePorts) Cwd() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cwd
}

func (f *FakePorts) AddDirs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.addDirs)
}

func (f *FakePorts) IsIdle() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.idle
}

func (f *FakePorts) WaitForIdle(ctx context.Context) error {
	f.mu.Lock()
	fn := f.WaitIdleFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return ctx.Err()
}

func (f *FakePorts) CustomEntries(customType string) []json.RawMessage {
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

func (f *FakePorts) LastAssistantStop() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastStop
}

func (f *FakePorts) AppendEntry(customType string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = []byte("null")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Entries = append(f.Entries, specpkg.Entry{Type: customType, Data: raw})
}

func (f *FakePorts) SendUserMessage(text string, opts specpkg.SendOpts) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Messages = append(f.Messages, SentMessage{Text: text, Opts: opts})
}

func (f *FakePorts) DropSteering() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.SteeringDrops++
}

func (f *FakePorts) NewSession(ctx context.Context, spec specpkg.NewSessionSpec) (bool, error) {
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

func (f *FakePorts) Current() *specpkg.Current {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.model == nil {
		return nil
	}
	cp := *f.model
	return &cp
}

func (f *FakePorts) Find(provider, id string) (specpkg.ModelRef, bool) {
	f.mu.Lock()
	fn := f.FindFn
	f.mu.Unlock()
	if fn != nil {
		return fn(provider, id)
	}
	return specpkg.ModelRef{Provider: provider, ID: id}, true
}

func (f *FakePorts) Info(provider, id string) (specpkg.ModelInfo, bool) {
	f.mu.Lock()
	fn := f.InfoFn
	f.mu.Unlock()
	if fn != nil {
		return fn(provider, id)
	}
	return specpkg.ModelInfo{}, false
}

func (f *FakePorts) SetModel(model specpkg.ModelRef) bool {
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
			f.model = &specpkg.Current{Provider: model.Provider, ID: model.ID, Thinking: thinking}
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
	f.model = &specpkg.Current{Provider: model.Provider, ID: model.ID, Thinking: thinking}
	f.SetModels = append(f.SetModels, model)
	return true
}

func (f *FakePorts) SetThinking(level string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ThinkingLevels = append(f.ThinkingLevels, level)
	if f.model != nil {
		f.model.Thinking = level
	}
}

func (f *FakePorts) APIKey(ctx context.Context, provider string) (string, error) {
	f.mu.Lock()
	fn := f.APIKeyFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, provider)
	}
	return "", nil
}

func (f *FakePorts) Available(ctx context.Context) ([]specpkg.Model, error) {
	f.mu.Lock()
	fn := f.AvailableFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return nil, nil
}

func (f *FakePorts) Complete(ctx context.Context, req specpkg.CompleteRequest) (specpkg.CompleteResponse, error) {
	f.mu.Lock()
	fn := f.CompleteFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return specpkg.CompleteResponse{}, fmt.Errorf("complete not scripted")
}

func (f *FakePorts) Classify(ctx context.Context, req specpkg.ClassifyRequest) (specpkg.ClassifyResult, error) {
	f.mu.Lock()
	fn := f.ClassifyFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return specpkg.ClassifyResult{}, fmt.Errorf("classify not scripted")
}

func (f *FakePorts) All() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.allTools)
}

func (f *FakePorts) Active() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.activeTools)
}

func (f *FakePorts) SetActive(names []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := slices.Clone(names)
	f.activeTools = cp
	f.ActiveToolsLog = append(f.ActiveToolsLog, slices.Clone(cp))
}

func (f *FakePorts) AgentDir() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.agentDir
}

func (f *FakePorts) Now() time.Time {
	f.mu.Lock()
	fn := f.NowFn
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (f *FakePorts) NewID() string {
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
