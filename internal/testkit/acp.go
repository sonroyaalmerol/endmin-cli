package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

type Script struct {
	StopReason     acp.StopReason
	Usage          *acp.PromptUsage
	MessageChunks  []string
	ThoughtChunks  []string
	Permission     *acp.PermissionRequest
	ToolCalls      []acp.ToolCall
	PlanEntries    []acp.PlanEntry
	IgnoreCancel   bool
	Delay          time.Duration
	SessionPrefix  string
	PromptHook     func(ctx context.Context, p acp.PromptParams)
	NewSessionHook func(ctx context.Context, p acp.NewSessionParams)
	NewSessionErr  string
	NewSessionFail int
	RejectModels   []string
	KnownSessions  []string

	AdvertiseFallbacks bool
}

type FakeACP struct {
	conn *acp.Conn

	mu             sync.Mutex
	script         Script
	calls          []string
	prompts        []acp.PromptParams
	newSessions    []acp.NewSessionParams
	modeCalls      []acp.SetModeParams
	modelCalls     []acp.SetModelParams
	configCalls    []acp.SetConfigOptionParams
	outcomes       []acp.PermissionOutcome
	permissions    int
	active         int
	rejectConfig   []string
	cancels        int
	sessionSeq     int
	cancel         chan struct{}
	closed         []string
	initializeIn   acp.InitializeParams
	resumes        []acp.ResumeSessionParams
	sessions       map[string]bool
	resumeDisabled bool
}

func NewFakeACPPair(ctx context.Context) (*acp.Conn, *FakeACP) {
	clientToAgentR, clientToAgentW := io.Pipe()
	agentToClientR, agentToClientW := io.Pipe()
	client := acp.NewConn(ctx, agentToClientR, clientToAgentW)
	fake := NewFakeACP(acp.NewConn(ctx, clientToAgentR, agentToClientW))
	return client, fake
}

func NewFakeACP(conn *acp.Conn) *FakeACP {
	fake := &FakeACP{conn: conn, cancel: make(chan struct{}), sessions: make(map[string]bool)}
	conn.SetRequestHandler(fake.handleRequest)
	conn.SetNotificationHandler(fake.handleNotification)
	return fake
}

func (f *FakeACP) Conn() *acp.Conn {
	return f.conn
}

func (f *FakeACP) Call(ctx context.Context, method string, params, result any) error {
	return f.conn.Call(ctx, method, params, result)
}

func (f *FakeACP) Notify(method string, params any) error {
	return f.conn.Notify(method, params)
}

func (f *FakeACP) SetScript(s Script) {
	f.mu.Lock()
	f.script = s
	for _, id := range s.KnownSessions {
		f.sessions[id] = true
	}
	f.mu.Unlock()
}

func (f *FakeACP) DisableResume() {
	f.mu.Lock()
	f.resumeDisabled = true
	f.mu.Unlock()
}

func (f *FakeACP) Resumes() []acp.ResumeSessionParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acp.ResumeSessionParams(nil), f.resumes...)
}

func (f *FakeACP) SetRejectConfigs(ids ...string) {
	f.mu.Lock()
	f.rejectConfig = append([]string(nil), ids...)
	f.mu.Unlock()
}

func (f *FakeACP) Prompts() []acp.PromptParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acp.PromptParams(nil), f.prompts...)
}

func (f *FakeACP) NewSessions() []acp.NewSessionParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acp.NewSessionParams(nil), f.newSessions...)
}

func (f *FakeACP) ModeCalls() []acp.SetModeParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acp.SetModeParams(nil), f.modeCalls...)
}

func (f *FakeACP) ModelCalls() []acp.SetModelParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acp.SetModelParams(nil), f.modelCalls...)
}

func (f *FakeACP) ConfigCalls() []acp.SetConfigOptionParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acp.SetConfigOptionParams(nil), f.configCalls...)
}

func (f *FakeACP) Outcomes() []acp.PermissionOutcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acp.PermissionOutcome(nil), f.outcomes...)
}

func (f *FakeACP) PermissionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.permissions
}

func (f *FakeACP) ActivePrompts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

func (f *FakeACP) CancelCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancels
}

func (f *FakeACP) ClosedSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.closed...)
}

func (f *FakeACP) InitializeParams() acp.InitializeParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.initializeIn
}

func (f *FakeACP) HasCall(method string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.calls, method)
}

func (f *FakeACP) record(method string) {
	f.mu.Lock()
	f.calls = append(f.calls, method)
	f.mu.Unlock()
}

func (f *FakeACP) handleNotification(_ context.Context, method string, params json.RawMessage) {
	f.record(method)
	if method != acp.MethodSessionCancel {
		return
	}
	f.mu.Lock()
	f.cancels++
	close(f.cancel)
	f.cancel = make(chan struct{})
	f.mu.Unlock()
}

func (f *FakeACP) handleRequest(ctx context.Context, method string, params json.RawMessage) (any, *acp.RPCError) {
	f.record(method)
	switch method {
	case acp.MethodInitialize:
		var p acp.InitializeParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
		}
		f.mu.Lock()
		f.initializeIn = p
		resumeDisabled := f.resumeDisabled
		f.mu.Unlock()
		caps := acp.AgentCapabilities{
			LoadSession:        true,
			PromptCapabilities: acp.PromptCapabilities{Image: true, EmbeddedContext: true},
		}
		if !resumeDisabled {
			caps.SessionCapabilities.Resume = json.RawMessage("{}")
		}
		return acp.InitializeResult{
			ProtocolVersion:   acp.ProtocolVersion,
			AgentCapabilities: caps,
			AgentInfo:         acp.Implementation{Name: "acptest", Version: "1"},
			AuthMethods:       []acp.AuthMethod{{ID: "oauth-personal", Name: "Log in with Google"}},
		}, nil
	case acp.MethodSessionNew:
		var p acp.NewSessionParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
		}
		f.mu.Lock()
		f.sessionSeq++
		prefix := f.script.SessionPrefix
		if prefix == "" {
			prefix = "session-"
		}
		id := fmt.Sprintf("%s%d", prefix, f.sessionSeq)
		f.sessions[id] = true
		f.newSessions = append(f.newSessions, p)
		hook := f.script.NewSessionHook
		advertiseFallbacks := f.script.AdvertiseFallbacks
		failure := ""
		if f.script.NewSessionErr != "" && f.script.NewSessionFail > 0 {
			failure = f.script.NewSessionErr
			f.script.NewSessionFail--
		}
		f.mu.Unlock()
		if failure != "" {
			return nil, &acp.RPCError{Code: acp.CodeInternalError, Message: failure}
		}
		if hook != nil {
			hook(ctx, p)
		}
		models, modes, configs := f.sessionDetails(advertiseFallbacks)
		return acp.NewSessionResult{
			SessionID:     id,
			Models:        &models,
			Modes:         &modes,
			ConfigOptions: configs,
		}, nil
	case acp.MethodSessionLoad:
		return acp.LoadSessionResult{Modes: &acp.SessionModes{CurrentModeID: "default"}}, nil
	case acp.MethodSessionResume:
		var p acp.ResumeSessionParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
		}
		f.mu.Lock()
		disabled := f.resumeDisabled
		known := f.sessions[p.SessionID]
		advertiseFallbacks := f.script.AdvertiseFallbacks
		if !disabled {
			f.resumes = append(f.resumes, p)
		}
		f.mu.Unlock()
		if disabled {
			return nil, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: "method not found: " + method}
		}
		if !known {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: fmt.Sprintf("unknown session: %s", p.SessionID)}
		}
		models, modes, configs := f.sessionDetails(advertiseFallbacks)
		return acp.ResumeSessionResult{Models: &models, Modes: &modes, ConfigOptions: configs}, nil
	case acp.MethodSessionSetMode:
		var p acp.SetModeParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
		}
		f.mu.Lock()
		f.modeCalls = append(f.modeCalls, p)
		f.mu.Unlock()
		return struct{}{}, nil
	case acp.MethodSessionSetModel:
		var p acp.SetModelParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
		}
		f.mu.Lock()
		f.modelCalls = append(f.modelCalls, p)
		rejected := slices.Contains(f.script.RejectModels, p.ModelID)
		f.mu.Unlock()
		if rejected {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: fmt.Sprintf("model %q is not available", p.ModelID)}
		}
		return struct{}{}, nil
	case acp.MethodSessionSetConfig:
		var p acp.SetConfigOptionParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
		}
		f.mu.Lock()
		f.configCalls = append(f.configCalls, p)
		rejected := false
		for _, id := range f.rejectConfig {
			if id == p.ConfigID {
				rejected = true
			}
		}
		if p.ConfigID == "model" && slices.Contains(f.script.RejectModels, p.Value) {
			rejected = true
		}
		f.mu.Unlock()
		if rejected {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: fmt.Sprintf("unknown config option: %s", p.ConfigID)}
		}
		return acp.SetConfigOptionResult{ConfigOptions: []acp.ConfigOption{{ID: p.ConfigID, CurrentValue: p.Value}}}, nil
	case acp.MethodSessionClose:
		var p acp.CloseSessionParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
		}
		f.mu.Lock()
		f.closed = append(f.closed, p.SessionID)
		f.mu.Unlock()
		return struct{}{}, nil
	case acp.MethodSessionPrompt:
		var p acp.PromptParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
		}
		f.mu.Lock()
		f.prompts = append(f.prompts, p)
		f.mu.Unlock()
		result, err := f.prompt(ctx, p)
		if err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInternalError, Message: err.Error()}
		}
		return result, nil
	default:
		return nil, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: "method not found: " + method}
	}
}

func (f *FakeACP) sessionDetails(advertiseFallbacks bool) (acp.SessionModels, acp.SessionModes, []acp.ConfigOption) {
	configs := []acp.ConfigOption{
		{ID: "model", Category: "model", Type: "select", CurrentValue: "gemini-4-neon", Options: []acp.ConfigOptionValue{{Value: "gemini-4-neon"}, {Value: "gemini-4-carbon"}}},
		{ID: "thought_level", Category: "thought_level", Type: "select", CurrentValue: "high", Options: []acp.ConfigOptionValue{{Value: "low"}, {Value: "medium"}, {Value: "high"}}},
		{ID: "mode", Category: "mode", Type: "select", CurrentValue: "default"},
	}
	if advertiseFallbacks {
		configs = append(configs, acp.ConfigOption{ID: "model_fallbacks", Category: "model_fallbacks", Type: "select"})
	}
	models := acp.SessionModels{
		AvailableModels: []acp.SessionModel{{ModelID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)"}, {ModelID: "gemini-4-neon-low", Name: "Gemini 4 Neon (Low)"}},
		CurrentModelID:  "gemini-4-neon-high",
	}
	modes := acp.SessionModes{
		CurrentModeID:  "default",
		AvailableModes: []acp.SessionMode{{ID: "default", Name: "Default"}, {ID: "plan", Name: "Plan"}, {ID: "accept-edits", Name: "Accept edits"}},
	}
	return models, modes, configs
}

func (f *FakeACP) prompt(ctx context.Context, p acp.PromptParams) (acp.PromptResult, error) {
	f.mu.Lock()
	f.active++
	script := f.script
	cancel := f.cancel
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
	}()
	if script.PromptHook != nil {
		script.PromptHook(ctx, p)
	}
	for _, text := range script.MessageChunks {
		if err := f.emit(p.SessionID, map[string]any{"sessionUpdate": acp.UpdateAgentMessageChunk, "content": acp.ContentBlock{Type: "text", Text: text}}); err != nil {
			return acp.PromptResult{}, err
		}
	}
	for _, text := range script.ThoughtChunks {
		if err := f.emit(p.SessionID, map[string]any{"sessionUpdate": acp.UpdateAgentThoughtChunk, "content": acp.ContentBlock{Type: "text", Text: text}}); err != nil {
			return acp.PromptResult{}, err
		}
	}
	for _, call := range script.ToolCalls {
		update := map[string]any{"sessionUpdate": acp.UpdateToolCall}
		raw, err := json.Marshal(call)
		if err != nil {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			continue
		}
		maps.Copy(update, fields)
		if err := f.emit(p.SessionID, update); err != nil {
			return acp.PromptResult{}, err
		}
	}
	if len(script.PlanEntries) > 0 {
		if err := f.emit(p.SessionID, map[string]any{"sessionUpdate": acp.UpdatePlan, "entries": script.PlanEntries}); err != nil {
			return acp.PromptResult{}, err
		}
	}
	if script.Permission != nil {
		req := *script.Permission
		req.SessionID = p.SessionID
		if len(req.Options) == 0 {
			req.Options = []acp.PermissionOption{
				{OptionID: "allow-once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
				{OptionID: "reject-once", Name: "Reject once", Kind: acp.PermissionRejectOnce},
			}
		}
		f.mu.Lock()
		f.permissions++
		f.mu.Unlock()
		var response acp.PermissionResponse
		if err := f.conn.Call(ctx, acp.MethodRequestPermission, req, &response); err != nil {
			return acp.PromptResult{}, err
		}
		f.mu.Lock()
		f.outcomes = append(f.outcomes, response.Outcome)
		f.mu.Unlock()
	}
	stop := script.StopReason
	if stop == "" {
		stop = acp.StopEndTurn
	}
	if script.IgnoreCancel {
		ignoreTimer := time.NewTimer(nonNegative(script.Delay))
		defer ignoreTimer.Stop()
		select {
		case <-ignoreTimer.C:
		case <-f.conn.Done():
		}
		return acp.PromptResult{StopReason: stop}, nil
	}
	scriptTimer := time.NewTimer(script.Delay)
	defer scriptTimer.Stop()
	select {
	case <-cancel:
		return acp.PromptResult{StopReason: acp.StopCancelled}, nil
	case <-scriptTimer.C:
		return acp.PromptResult{StopReason: stop, Usage: script.Usage}, nil
	case <-f.conn.Done():
		return acp.PromptResult{}, acp.ErrClosed
	}
}

func (f *FakeACP) emit(sessionID string, update map[string]any) error {
	envelope := map[string]any{"sessionId": sessionID, "update": update}
	return f.conn.Notify(acp.MethodSessionUpdate, envelope)
}

func nonNegative(d time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return time.Millisecond
}

type ACPHost struct {
	mu             sync.Mutex
	fake           *FakeACP
	starts         int
	script         *Script
	resumeDisabled bool
}

func NewACPHost() *ACPHost {
	return &ACPHost{}
}

func (h *ACPHost) Fake() *FakeACP {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.fake
}

// Starts is how many agent processes were started.
func (h *ACPHost) Starts() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.starts
}

func (h *ACPHost) DisableResume() {
	h.mu.Lock()
	h.resumeDisabled = true
	fake := h.fake
	h.mu.Unlock()
	if fake != nil {
		fake.DisableResume()
	}
}

func (h *ACPHost) SetScript(s Script) {
	h.mu.Lock()
	h.script = &s
	fake := h.fake
	h.mu.Unlock()
	if fake != nil {
		fake.SetScript(s)
	}
}

// SessionStarter is Starter for tests about sessions alone: it starts no
// processes for workers, so the fake is always the session's.
func (h *ACPHost) SessionStarter() acp.Starter {
	start := h.Starter()
	return func(ctx context.Context, cfg acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		if strings.HasPrefix(cfg.Agent, "endmin-") {
			return nil, nil, nil, errors.New("testkit: no worker processes here")
		}
		return start(ctx, cfg, args)
	}
}

func (h *ACPHost) Starter() acp.Starter {
	return func(ctx context.Context, _ acp.Config, _ []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		clientToAgentR, clientToAgentW := io.Pipe()
		agentToClientR, agentToClientW := io.Pipe()
		conn := acp.NewConn(ctx, clientToAgentR, agentToClientW)
		fake := NewFakeACP(conn)
		h.mu.Lock()
		h.fake = fake
		h.starts++
		script := h.script
		resumeDisabled := h.resumeDisabled
		h.mu.Unlock()
		if resumeDisabled {
			fake.DisableResume()
		}
		if script != nil {
			fake.SetScript(*script)
		}
		command := NewCommand(func() error { return agentToClientW.Close() })
		command.exited = conn.Done()
		return agentToClientR, clientToAgentW, command, nil
	}
}

type Command struct {
	once   sync.Once
	done   chan struct{}
	exited <-chan struct{}
	onExit func() error
	err    error
}

func NewCommand(onExit func() error) *Command {
	return &Command{done: make(chan struct{}), onExit: onExit}
}

func (c *Command) Wait() error {
	select {
	case <-c.done:
	case <-c.exited:
		c.stop()
	}
	return c.err
}

func (c *Command) Kill() error {
	c.stop()
	return c.err
}

func (c *Command) Signal(os.Signal) error {
	c.stop()
	return c.err
}

func (c *Command) stop() {
	c.once.Do(func() {
		if c.onExit != nil {
			c.err = c.onExit()
		}
		close(c.done)
	})
}

func Close(t *testing.T, conns ...*acp.Conn) {
	t.Helper()
	for _, conn := range conns {
		if err := conn.Close(); err != nil {
			t.Errorf("close connection: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()
	for _, conn := range conns {
		if err := conn.Wait(ctx); err != nil {
			t.Errorf("wait for connection: %v", err)
		}
	}
}

func PromptText(p acp.PromptParams) string {
	var parts []string
	for _, block := range p.Prompt {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func PromptTexts(prompts []acp.PromptParams) []string {
	out := make([]string, 0, len(prompts))
	for _, prompt := range prompts {
		out = append(out, PromptText(prompt))
	}
	return out
}

func ProbeScript(delay time.Duration, toolCallID string, starter *ACPHost) (Script, *Errors) {
	errs := &Errors{}
	script := Script{
		Delay: delay,
		Permission: &acp.PermissionRequest{
			ToolCall: acp.ToolCallUpdate{ToolCallID: toolCallID, Name: "custom_tool", Kind: acp.ToolKindOther},
		},
	}
	script.PromptHook = func(ctx context.Context, prompt acp.PromptParams) {
		if !strings.Contains(PromptText(prompt), researchMarker) {
			return
		}
		fake := starter.Fake()
		if fake == nil {
			return
		}
		path, token, ok := BridgeFrom(fake.NewSessions())
		if !ok {
			return
		}
		result, err := CallBridge(ctx, path, token, "workflow_control", map[string]any{"stage": "execute", "brief": "permission probe"})
		if err != nil {
			errs.Add(err)
			return
		}
		if result.IsError {
			errs.Add(fmt.Errorf("bridge: %s", result.Text))
		}
	}
	return script, errs
}

type NopWriteCloser struct{}

func (NopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }

func (NopWriteCloser) Close() error { return nil }

// researchMarker starts the prompt of the Research stage.
const researchMarker = "Endmin Research ("
