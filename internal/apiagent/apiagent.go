package apiagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
	"github.com/sonroyaalmerol/endmin-cli/internal/idgen"
	"github.com/sonroyaalmerol/endmin-cli/internal/mcp"
)

const (
	agentName            = "endmin-api"
	agentVersion         = "1"
	defaultMaxTurns      = 100
	modelConfigID        = "model"
	modelConfigFallbacks = "model_fallbacks"
	effortConfigID       = "thought_level"
	effortLow            = "low"
	effortMedium         = "medium"
	effortHigh           = "high"
	modeDefault          = "default"
	modePlan             = "plan"
	sessionPrefix        = "api-"
	callIDPrefix         = "call_"
	mcpTimeout           = 30 * time.Second
)

var (
	ErrNoClient        = errors.New("apiagent: no completer")
	ErrSessionNotFound = errors.New("apiagent: session not found")
	ErrSessionClosed   = errors.New("apiagent: the session is closed")
	ErrPromptBusy      = errors.New("apiagent: the session is already prompting")
)

type Options struct {
	Client        Completer
	Models        []string
	Default       string
	MaxTurns      int
	Logger        *slog.Logger
	ContextWindow func(model string) int
	Dial          func(ctx context.Context, server acp.McpServer, cwd string) (io.ReadCloser, io.WriteCloser, func() error, error)
}

type Completer interface {
	Complete(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error)
}

type StreamCompleter interface {
	Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error)
}

type agent struct {
	opts    Options
	conn    *acp.Conn
	log     *slog.Logger
	baseEnv []string
	token   string

	mu       sync.Mutex
	sessions map[string]*session
	seq      int
	closed   bool
}

type session struct {
	id           string
	cwd          string
	addDirs      []string
	systemPrompt string
	conn         *acp.Conn
	servers      []*serverConnection
	tools        map[string]toolBinding
	toolList     []llm.ToolSpec
	logger       *slog.Logger

	mu        sync.Mutex
	history   []llm.Message
	model     string
	fallbacks []string
	ledger    *failover.Ledger
	mode      string
	effort    string
	running   bool
	cancelled bool
	closed    bool
	cancel    context.CancelFunc
}

type toolBinding struct {
	name   string
	server string
	conn   *mcp.Conn
}

type serverConnection struct {
	name   string
	conn   *mcp.Conn
	tools  []mcp.Tool
	closer func() error
	once   sync.Once
	err    error
}

type command struct {
	once   sync.Once
	done   chan struct{}
	exited <-chan struct{}
	close  func() error
	err    error
}

type messageChunk struct {
	SessionUpdate string           `json:"sessionUpdate"`
	Content       acp.ContentBlock `json:"content"`
}

type toolCallUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	acp.ToolCallUpdate
}

type usageUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	acp.UsageUpdate
}

type configOptionUpdate struct {
	SessionUpdate string             `json:"sessionUpdate"`
	ConfigOptions []acp.ConfigOption `json:"configOptions"`
}

type wireUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

type sessionUpdateEnvelope struct {
	SessionID string `json:"sessionId"`
	Update    any    `json:"update"`
}

func Starter(opts Options) acp.Starter {
	return func(ctx context.Context, cfg acp.Config, _ []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		if opts.Client == nil {
			return nil, nil, nil, ErrNoClient
		}
		clientToAgentR, clientToAgentW := io.Pipe()
		agentToClientR, agentToClientW := io.Pipe()
		a := newAgent(opts)
		a.baseEnv = slices.Clone(cfg.Env)
		conn := acp.NewConn(ctx, clientToAgentR, agentToClientW)
		a.conn = conn
		conn.SetRequestHandler(a.handleRequest)
		conn.SetNotificationHandler(a.handleNotification)
		cmd := &command{
			done:   make(chan struct{}),
			exited: conn.Done(),
			close: func() error {
				return a.close(clientToAgentR, clientToAgentW, agentToClientW)
			},
		}
		return agentToClientR, clientToAgentW, cmd, nil
	}
}

func newAgent(opts Options) *agent {
	if opts.MaxTurns <= 0 {
		opts.MaxTurns = defaultMaxTurns
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &agent{
		opts:     opts,
		log:      opts.Logger,
		sessions: make(map[string]*session),
		token:    sessionToken(),
	}
}

func sessionToken() string {
	token, err := idgen.RandomHex(4)
	if err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return token
}

func (c *command) Wait() error {
	select {
	case <-c.done:
	case <-c.exited:
		c.stop()
	}
	return c.err
}

func (c *command) Kill() error {
	c.stop()
	return c.err
}

func (c *command) Signal(os.Signal) error {
	c.stop()
	return c.err
}

func (c *command) stop() {
	c.once.Do(func() {
		c.err = c.close()
		close(c.done)
	})
}

func (a *agent) handleRequest(ctx context.Context, method string, params json.RawMessage) (any, *acp.RPCError) {
	switch method {
	case acp.MethodInitialize:
		return initialize(params)
	case acp.MethodSessionNew:
		return a.newSession(ctx, params)
	case acp.MethodSessionPrompt:
		return a.prompt(ctx, params)
	case acp.MethodSessionSetMode:
		return a.setMode(params)
	case acp.MethodSessionSetModel:
		return a.setModel(params)
	case acp.MethodSessionSetConfig:
		return a.setConfig(params)
	case acp.MethodSessionClose:
		return a.closeSession(params)
	default:
		return nil, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: "method not found: " + method}
	}
}

func (a *agent) handleNotification(_ context.Context, method string, params json.RawMessage) {
	if method != acp.MethodSessionCancel {
		return
	}
	var p acp.CancelParams
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}
	if s := a.session(p.SessionID); s != nil {
		s.cancelPrompt()
	}
}

func initialize(params json.RawMessage) (any, *acp.RPCError) {
	var p acp.InitializeParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, invalidParams(err)
		}
	}
	return acp.InitializeResult{
		ProtocolVersion: acp.ProtocolVersion,
		AgentCapabilities: acp.AgentCapabilities{
			PromptCapabilities: acp.PromptCapabilities{EmbeddedContext: true},
			Meta:               json.RawMessage(`{"antigravity":{"systemPrompt":{"append":true}}}`),
		},
		AgentInfo:   acp.Implementation{Name: agentName, Version: agentVersion},
		AuthMethods: []acp.AuthMethod{},
	}, nil
}

func (a *agent) newSession(ctx context.Context, params json.RawMessage) (any, *acp.RPCError) {
	var p acp.NewSessionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	s := &session{
		cwd:     p.Cwd,
		addDirs: append([]string(nil), p.AdditionalDirectories...),
		mode:    modeDefault,
		model:   a.defaultModel(),
		tools:   make(map[string]toolBinding),
		conn:    a.conn,
		logger:  a.log,
		ledger:  failover.NewLedger(nil),
	}
	if p.Meta != nil && p.Meta.Antigravity != nil && p.Meta.Antigravity.SystemPrompt != nil {
		s.systemPrompt = p.Meta.Antigravity.SystemPrompt.Append
	}
	if s.systemPrompt != "" {
		s.history = append(s.history, llm.Message{Role: "system", Content: s.systemPrompt})
	}
	roots := append([]string{p.Cwd}, p.AdditionalDirectories...)
	var servers []*serverConnection
	for _, server := range p.McpServers {
		if strings.TrimSpace(server.Command) == "" {
			continue
		}
		conn, err := a.dial(ctx, server, p.Cwd, roots)
		if err != nil {
			for _, existing := range servers {
				err = errors.Join(err, existing.close())
			}
			return nil, &acp.RPCError{Code: acp.CodeInternalError, Message: err.Error()}
		}
		servers = append(servers, conn)
	}
	s.servers = servers
	for _, server := range servers {
		for _, tool := range server.tools {
			if _, exists := s.tools[tool.Name]; exists {
				continue
			}
			s.tools[tool.Name] = toolBinding{name: tool.Name, server: server.name, conn: server.conn}
			s.toolList = append(s.toolList, llm.ToolSpec{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  tool.InputSchema,
			})
		}
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		var err error
		for _, server := range servers {
			err = errors.Join(err, server.close())
		}
		return nil, &acp.RPCError{Code: acp.CodeInternalError, Message: errors.Join(ErrSessionClosed, err).Error()}
	}
	a.seq++
	s.id = sessionPrefix + a.token + "-" + strconv.Itoa(a.seq)
	a.sessions[s.id] = s
	a.mu.Unlock()
	return acp.NewSessionResult{
		SessionID: s.id,
		Models: &acp.SessionModels{
			AvailableModels: a.sessionModels(),
			CurrentModelID:  s.model,
		},
		Modes: &acp.SessionModes{
			CurrentModeID: s.mode,
			AvailableModes: []acp.SessionMode{
				{ID: modePlan, Name: "Plan"},
				{ID: modeDefault, Name: "Default"},
			},
		},
		ConfigOptions: []acp.ConfigOption{
			a.modelConfig(s.model),
			effortConfig(s.effort),
			fallbacksConfig(),
		},
	}, nil
}

func (a *agent) prompt(ctx context.Context, params json.RawMessage) (any, *acp.RPCError) {
	var p acp.PromptParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	s := a.session(p.SessionID)
	if s == nil {
		return nil, notFound(p.SessionID)
	}
	promptCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := s.begin(cancel); err != nil {
		return nil, &acp.RPCError{Code: acp.CodeInvalidRequest, Message: err.Error()}
	}
	defer s.end()
	s.appendUser(promptText(p.Prompt))
	stop, err := s.run(promptCtx, a.opts)
	if err != nil {
		return nil, &acp.RPCError{Code: acp.CodeInternalError, Message: err.Error()}
	}
	return acp.PromptResult{StopReason: stop}, nil
}

func (a *agent) setMode(params json.RawMessage) (any, *acp.RPCError) {
	var p acp.SetModeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	s := a.session(p.SessionID)
	if s == nil {
		return nil, notFound(p.SessionID)
	}
	if p.ModeID != modePlan && p.ModeID != modeDefault {
		return nil, invalidParams(fmt.Errorf("unknown mode %q", p.ModeID))
	}
	s.setMode(p.ModeID)
	return struct{}{}, nil
}

func (a *agent) setModel(params json.RawMessage) (any, *acp.RPCError) {
	var p acp.SetModelParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	s := a.session(p.SessionID)
	if s == nil {
		return nil, notFound(p.SessionID)
	}
	if _, _, ok := splitModel(p.ModelID); !ok {
		return nil, invalidParams(fmt.Errorf("model %q must be provider/model", p.ModelID))
	}
	if !a.modelAllowed(p.ModelID) {
		return nil, invalidParams(fmt.Errorf("model %q is not available", p.ModelID))
	}
	s.setModel(p.ModelID)
	return struct{}{}, nil
}

func (a *agent) setConfig(params json.RawMessage) (any, *acp.RPCError) {
	var p acp.SetConfigOptionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	s := a.session(p.SessionID)
	if s == nil {
		return nil, notFound(p.SessionID)
	}
	switch p.ConfigID {
	case modelConfigID:
		if _, _, ok := splitModel(p.Value); !ok {
			return nil, invalidParams(fmt.Errorf("model %q must be provider/model", p.Value))
		}
		if !a.modelAllowed(p.Value) {
			return nil, invalidParams(fmt.Errorf("model %q is not available", p.Value))
		}
		s.setModel(p.Value)
	case modelConfigFallbacks:
		fallbacks, err := parseFallbacks(p.Value)
		if err != nil {
			return nil, invalidParams(err)
		}
		s.setFallbacks(fallbacks)
	case effortConfigID:
		if !validEffort(p.Value) {
			return nil, invalidParams(fmt.Errorf("unknown effort %q", p.Value))
		}
		s.setEffort(p.Value)
	default:
		return nil, invalidParams(fmt.Errorf("unknown config option %q", p.ConfigID))
	}
	return acp.SetConfigOptionResult{
		ConfigOptions: []acp.ConfigOption{{ID: p.ConfigID, CurrentValue: p.Value}},
	}, nil
}

func (a *agent) closeSession(params json.RawMessage) (any, *acp.RPCError) {
	var p acp.CloseSessionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	a.mu.Lock()
	s := a.sessions[p.SessionID]
	delete(a.sessions, p.SessionID)
	a.mu.Unlock()
	if s != nil {
		if err := s.close(); err != nil {
			return nil, &acp.RPCError{Code: acp.CodeInternalError, Message: err.Error()}
		}
	}
	return struct{}{}, nil
}

func (a *agent) close(clientToAgentR io.Closer, clientToAgentW io.WriteCloser, agentToClientW io.WriteCloser) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	sessions := make([]*session, 0, len(a.sessions))
	for _, s := range a.sessions {
		sessions = append(sessions, s)
	}
	a.sessions = make(map[string]*session)
	a.mu.Unlock()
	var err error
	for _, s := range sessions {
		err = errors.Join(err, s.close())
	}
	if a.conn != nil {
		err = errors.Join(err, a.conn.Close())
	}
	err = errors.Join(err,
		errs.IgnoreClosed(clientToAgentR.Close()),
		errs.IgnoreClosed(clientToAgentW.Close()),
		errs.IgnoreClosed(agentToClientW.Close()),
	)
	return err
}

func (a *agent) session(id string) *session {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[id]
}

func (a *agent) defaultModel() string {
	if value := strings.TrimSpace(a.opts.Default); value != "" {
		return value
	}
	if len(a.opts.Models) > 0 {
		return a.opts.Models[0]
	}
	return ""
}

func (a *agent) sessionModels() []acp.SessionModel {
	models := make([]acp.SessionModel, 0, len(a.opts.Models))
	for _, id := range a.opts.Models {
		models = append(models, acp.SessionModel{ModelID: id, Name: id})
	}
	return models
}

func (a *agent) modelConfig(current string) acp.ConfigOption {
	options := make([]acp.ConfigOptionValue, 0, len(a.opts.Models))
	for _, id := range a.opts.Models {
		options = append(options, acp.ConfigOptionValue{Value: id, Name: id})
	}
	return acp.ConfigOption{
		ID:           modelConfigID,
		Name:         "Model",
		Category:     modelConfigID,
		Type:         "select",
		CurrentValue: current,
		Options:      options,
	}
}

func fallbacksConfig() acp.ConfigOption {
	return acp.ConfigOption{
		ID:           modelConfigFallbacks,
		Name:         "Model fallbacks",
		Category:     modelConfigFallbacks,
		Type:         "text",
		CurrentValue: "[]",
	}
}

func parseFallbacks(value string) ([]string, error) {
	trimmed := strings.TrimSpace(value)
	out := []string{}
	if trimmed == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, fmt.Errorf("model fallbacks must be a JSON array: %w", err)
	}
	for _, model := range out {
		if _, _, ok := splitModel(model); !ok {
			return nil, fmt.Errorf("model %q must be provider/model", model)
		}
	}
	return out, nil
}

func (a *agent) modelAllowed(model string) bool {
	return len(a.opts.Models) == 0 || slices.Contains(a.opts.Models, model)
}

func effortConfig(current string) acp.ConfigOption {
	return acp.ConfigOption{
		ID:           effortConfigID,
		Name:         "Effort",
		Category:     effortConfigID,
		Type:         "select",
		CurrentValue: current,
		Options: []acp.ConfigOptionValue{
			{Value: effortLow, Name: "Low"},
			{Value: effortMedium, Name: "Medium"},
			{Value: effortHigh, Name: "High"},
		},
	}
}

func (a *agent) dial(ctx context.Context, server acp.McpServer, cwd string, roots []string) (*serverConnection, error) {
	dial := a.opts.Dial
	if dial == nil {
		dial = func(ctx context.Context, server acp.McpServer, cwd string) (io.ReadCloser, io.WriteCloser, func() error, error) {
			return execDial(ctx, server, cwd, a.baseEnv)
		}
	}
	r, w, closer, err := dial(ctx, server, cwd)
	if err != nil {
		return nil, fmt.Errorf("mcp server %s: %w", server.Name, err)
	}
	conn := mcp.NewConn(ctx, r, w, mcp.ServerInfo{Name: agentName, Version: agentVersion})
	conn.SetRoots(roots)
	startCtx, cancel := context.WithTimeout(ctx, mcpTimeout)
	defer cancel()
	if err := conn.Initialize(startCtx); err != nil {
		return nil, errors.Join(fmt.Errorf("mcp server %s: %w", server.Name, err), closer(), conn.Close())
	}
	tools, err := conn.ListTools(startCtx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("mcp server %s: %w", server.Name, err), closer(), conn.Close())
	}
	return &serverConnection{name: server.Name, conn: conn, tools: tools, closer: closer}, nil
}

func (s *serverConnection) close() error {
	s.once.Do(func() {
		s.err = errors.Join(s.closer(), s.conn.Close())
	})
	return s.err
}

func (s *session) begin(cancel context.CancelFunc) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrSessionClosed
	}
	if s.running {
		return ErrPromptBusy
	}
	s.running = true
	s.cancel = cancel
	if s.cancelled {
		cancel()
	}
	return nil
}

func (s *session) end() {
	s.mu.Lock()
	s.running = false
	s.cancel = nil
	s.cancelled = false
	s.mu.Unlock()
}

func (s *session) cancelPrompt() {
	s.mu.Lock()
	s.cancelled = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *session) wasCancelled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancelled
}

func (s *session) appendUser(text string) {
	s.mu.Lock()
	s.history = append(s.history, llm.Message{Role: "user", Content: text})
	s.mu.Unlock()
}

func (s *session) appendAssistant(content string, calls []llm.ToolCall) {
	s.mu.Lock()
	s.history = append(s.history, llm.Message{Role: "assistant", Content: content, ToolCalls: slices.Clone(calls)})
	s.mu.Unlock()
}

func (s *session) appendTool(id, text string) {
	s.mu.Lock()
	s.history = append(s.history, llm.Message{Role: "tool", ToolCallID: id, Content: text})
	s.mu.Unlock()
}

func (s *session) appendCancelled(calls []llm.ToolCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, call := range calls {
		s.history = append(s.history, llm.Message{Role: "tool", ToolCallID: call.ID, Content: "cancelled"})
	}
}

func (s *session) setMode(mode string) {
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}

func (s *session) setModel(model string) {
	s.mu.Lock()
	s.model = model
	s.mu.Unlock()
}

func (s *session) setFallbacks(models []string) {
	s.mu.Lock()
	s.fallbacks = slices.Clone(models)
	s.mu.Unlock()
}

func (s *session) nextFallback() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.fallbacks) > 0 {
		next := s.fallbacks[0]
		s.fallbacks = s.fallbacks[1:]
		if next == "" || next == s.model {
			continue
		}
		if ok, _ := s.ledger.Usable(next); !ok {
			continue
		}
		return next, true
	}
	return "", false
}

func (s *session) setEffort(effort string) {
	s.mu.Lock()
	s.effort = effort
	s.mu.Unlock()
}

func (s *session) run(ctx context.Context, opts Options) (acp.StopReason, error) {
	for turn := 0; turn < opts.MaxTurns; turn++ {
		if err := ctx.Err(); err != nil {
			return s.stopReason(err)
		}
		s.mu.Lock()
		messages := slices.Clone(s.history)
		model := s.model
		effort := s.effort
		tools := slices.Clone(s.toolList)
		s.mu.Unlock()
		response, model, err := s.completeWithFailover(ctx, opts, messages, tools, effort, model)
		if err != nil {
			if ctx.Err() != nil {
				return s.stopReason(err)
			}
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return s.stopReason(err)
		}
		if usage, ok := parseUsage(response.Usage); ok {
			usage.Size = contextSize(opts.ContextWindow, model)
			if err := s.emit(usageUpdate{SessionUpdate: acp.UpdateUsage, UsageUpdate: usage}); err != nil {
				s.logger.Debug("apiagent: session update", "error", err)
			}
		}
		calls := normalizeCalls(response.ToolCalls, turn)
		s.appendAssistant(response.Content, calls)
		if len(calls) == 0 {
			if response.FinishReason == "length" {
				return acp.StopMaxTokens, nil
			}
			return acp.StopEndTurn, nil
		}
		for i, call := range calls {
			if err := ctx.Err(); err != nil {
				s.appendCancelled(calls[i:])
				return s.stopReason(err)
			}
			text := s.callTool(ctx, call)
			if err := ctx.Err(); err != nil {
				s.appendCancelled(calls[i:])
				return s.stopReason(err)
			}
			s.appendTool(call.ID, text)
		}
	}
	return acp.StopMaxTurnRequests, nil
}

func (s *session) completeWithFailover(ctx context.Context, opts Options, messages []llm.Message, tools []llm.ToolSpec, effort, model string) (llm.ChatResponse, string, error) {
	attempts := make([]failover.Attempt, 0, 1)
	for {
		provider, id, ok := splitModel(model)
		if !ok {
			return llm.ChatResponse{}, model, fmt.Errorf("the model %q must be provider/model", model)
		}
		response, partial, err := s.complete(ctx, opts.Client, llm.ChatRequest{
			Provider:        provider,
			Model:           id,
			Messages:        messages,
			Tools:           tools,
			ReasoningEffort: effort,
		})
		if err == nil {
			return response, model, nil
		}
		if ctx.Err() != nil {
			return llm.ChatResponse{}, model, err
		}
		kind := failover.Classify(err)
		if kind == failover.None {
			return llm.ChatResponse{}, model, err
		}
		reason := failover.Label(kind)
		if reason == "" {
			reason = err.Error()
		}
		s.ledger.Mark(model, kind, 0)
		attempts = append(attempts, failover.Attempt{Model: model, Reason: reason})
		next, ok := s.nextFallback()
		if !ok {
			return llm.ChatResponse{}, model, &failover.ExhaustedError{Slot: "model", Attempts: attempts}
		}
		s.switchModel(model, next, reason, partial)
		model = next
	}
}

func (s *session) switchModel(previous, next, reason string, partial bool) {
	s.setModel(next)
	if err := s.emit(configOptionUpdate{
		SessionUpdate: acp.UpdateConfigOption,
		ConfigOptions: []acp.ConfigOption{{ID: modelConfigID, CurrentValue: next}},
	}); err != nil {
		s.logger.Debug("apiagent: session update", "error", err)
	}
	notice := fmt.Sprintf("Switched to %s (%s: %s)", next, previous, reason)
	if partial {
		notice = fmt.Sprintf("\n\n— partial reply from %s discarded (%s); retrying with %s —\n\n", previous, reason, next)
	}
	if err := s.emitMessage(notice); err != nil {
		s.logger.Debug("apiagent: session update", "error", err)
	}
}

func (s *session) complete(ctx context.Context, client Completer, request llm.ChatRequest) (llm.ChatResponse, bool, error) {
	streamer, ok := client.(StreamCompleter)
	if !ok {
		response, err := client.Complete(ctx, request)
		if err != nil {
			return llm.ChatResponse{}, false, err
		}
		if err := ctx.Err(); err != nil {
			return llm.ChatResponse{}, false, err
		}
		if response.Reasoning != "" {
			if err := s.emitThought(response.Reasoning); err != nil {
				return llm.ChatResponse{}, false, err
			}
		}
		if response.Content != "" {
			if err := s.emitMessage(response.Content); err != nil {
				return llm.ChatResponse{}, false, err
			}
		}
		return response, false, nil
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var emitErr error
	partial := false
	response, err := streamer.Stream(streamCtx, request, func(delta llm.Delta) {
		if emitErr != nil {
			return
		}
		if delta.Reasoning != "" {
			if err := s.emitThought(delta.Reasoning); err != nil {
				emitErr = err
				cancel()
				return
			}
		}
		if delta.Content != "" {
			partial = true
			if err := s.emitMessage(delta.Content); err != nil {
				emitErr = err
				cancel()
			}
		}
	})
	if emitErr != nil {
		return llm.ChatResponse{}, partial, emitErr
	}
	if err != nil {
		return llm.ChatResponse{}, partial, err
	}
	return response, partial, nil
}

func (s *session) emitThought(text string) error {
	return s.emit(messageChunk{SessionUpdate: acp.UpdateAgentThoughtChunk, Content: acp.TextBlock(text)})
}

func (s *session) emitMessage(text string) error {
	return s.emit(messageChunk{SessionUpdate: acp.UpdateAgentMessageChunk, Content: acp.TextBlock(text)})
}

func (s *session) stopReason(err error) (acp.StopReason, error) {
	if s.wasCancelled() {
		return acp.StopCancelled, nil
	}
	return "", err
}

func (s *session) callTool(ctx context.Context, call llm.ToolCall) string {
	args := json.RawMessage(call.Arguments)
	if len(args) == 0 || !json.Valid(args) || isNullJSON(args) {
		args = json.RawMessage(`{}`)
	}
	binding, ok := s.tool(call.Name)
	if !ok {
		return "error: unknown tool " + call.Name
	}
	server := binding.server
	title := "mcp_" + server + "_" + call.Name
	kind := toolKind(call.Name)
	input := bridgeInput(server, call.Name, args)
	if err := s.emit(toolCallUpdate{
		SessionUpdate: acp.UpdateToolCall,
		ToolCallID:    call.ID,
		Title:         title,
		Kind:          kind,
		Status:        acp.ToolStatusInProgress,
		RawInput:      input,
	}); err != nil {
		s.logger.Debug("apiagent: session update", "error", err)
	}
	result, err := binding.conn.CallTool(ctx, call.Name, args)
	if err != nil {
		text := "error: " + err.Error()
		s.emitToolResult(call.ID, title, kind, input, text, true)
		return text
	}
	text := llm.ClipToolText(result.Text)
	s.emitToolResult(call.ID, title, kind, input, text, result.IsError)
	return text
}

func (s *session) tool(name string) (toolBinding, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	binding, ok := s.tools[name]
	return binding, ok
}

func (s *session) emitToolResult(id, title, kind string, input json.RawMessage, text string, failed bool) {
	status := acp.ToolStatusCompleted
	if failed {
		status = acp.ToolStatusFailed
	}
	err := s.emit(toolCallUpdate{
		SessionUpdate: acp.UpdateToolCallUpdate,
		ToolCallID:    id,
		Title:         title,
		Kind:          kind,
		Status:        status,
		RawInput:      input,
		Content: []acp.ToolCallContent{{
			Type:    "content",
			Content: &acp.ContentBlock{Type: "text", Text: text},
		}},
	})
	if err != nil {
		s.logger.Debug("apiagent: session update", "error", err)
	}
}

func (s *session) emit(update any) error {
	if s.conn == nil {
		return ErrSessionClosed
	}
	return s.conn.Notify(acp.MethodSessionUpdate, sessionUpdateEnvelope{SessionID: s.id, Update: update})
}

func (s *session) close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	cancel := s.cancel
	servers := s.servers
	s.servers = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	var err error
	for _, server := range servers {
		err = errors.Join(err, server.close())
	}
	return err
}

func splitModel(value string) (string, string, bool) {
	provider, id, ok := strings.Cut(strings.TrimSpace(value), "/")
	if !ok || provider == "" || id == "" {
		return "", "", false
	}
	return provider, id, true
}

func promptText(blocks []acp.ContentBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		switch {
		case block.Type == "text":
			parts = append(parts, block.Text)
		case block.Resource != nil && block.Resource.Text != "":
			parts = append(parts, block.Resource.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func normalizeCalls(calls []llm.ToolCall, turn int) []llm.ToolCall {
	out := slices.Clone(calls)
	for i := range out {
		if out[i].ID == "" {
			out[i].ID = fmt.Sprintf("%s%d_%d", callIDPrefix, turn, i)
		}
	}
	return out
}

func bridgeInput(server, tool string, args json.RawMessage) json.RawMessage {
	data, err := json.Marshal(map[string]any{
		"server":    server,
		"tool":      tool,
		"arguments": args,
	})
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return data
}

func validEffort(value string) bool {
	return value == effortLow || value == effortMedium || value == effortHigh
}

func contextSize(window func(model string) int, model string) int64 {
	if window == nil {
		return 0
	}
	size := window(model)
	if size <= 0 {
		return 0
	}
	return int64(size)
}

func parseUsage(raw json.RawMessage) (acp.UsageUpdate, bool) {
	if isNullJSON(raw) {
		return acp.UsageUpdate{}, false
	}
	var wire wireUsage
	if err := json.Unmarshal(raw, &wire); err != nil {
		return acp.UsageUpdate{}, false
	}
	total := wire.TotalTokens
	if total == 0 {
		total = wire.PromptTokens + wire.CompletionTokens
	}
	return acp.UsageUpdate{
		Used: total,
		Meta: &acp.UsageMeta{PromptTokens: wire.PromptTokens, CompletionTokens: wire.CompletionTokens},
	}, true
}

func isNullJSON(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

func invalidParams(err error) *acp.RPCError {
	return &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
}

func notFound(id string) *acp.RPCError {
	return &acp.RPCError{Code: acp.CodeNotFound, Message: fmt.Sprintf("%s: %s", ErrSessionNotFound.Error(), id)}
}

func execDial(_ context.Context, server acp.McpServer, cwd string, baseEnv []string) (io.ReadCloser, io.WriteCloser, func() error, error) {
	cmd := exec.Command(server.Command, server.Args...)
	cmd.Dir = cwd
	cmd.Env = dialEnv(baseEnv, server.Env)
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, errors.Join(err, stdin.Close())
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, errors.Join(err, stdin.Close(), stdout.Close())
	}
	closer := func() error {
		killErr := cmd.Process.Kill()
		waitErr := cmd.Wait()
		if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok && exitErr != nil {
			waitErr = nil
		}
		return errors.Join(
			errs.IgnoreClosed(killErr),
			waitErr,
			errs.IgnoreClosed(stdin.Close()),
			errs.IgnoreClosed(stdout.Close()),
		)
	}
	return stdout, stdin, closer, nil
}

func dialEnv(baseEnv []string, serverEnv []acp.EnvVar) []string {
	base := baseEnv
	if base == nil {
		base = os.Environ()
	}
	return append(slices.Clone(base), envPairs(serverEnv)...)
}

func envPairs(env []acp.EnvVar) []string {
	out := make([]string, 0, len(env))
	for _, item := range env {
		out = append(out, item.Name+"="+item.Value)
	}
	return out
}
