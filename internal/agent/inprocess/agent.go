// Package inprocess serves ACP sessions through model APIs in the host process.
package inprocess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	agentName            = "endmin-api"
	agentVersion         = "1"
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
	steerTimeout         = 5 * time.Second
	cutCallText          = "error: not run: your reply reached the model's output limit before this call's arguments were complete. Send it again, shorter: point to files instead of quoting them, or split the content across calls."

	roleTool = "tool"

	sessionUpdateLogMessage = "apiagent: session update"
	errorAttribute          = "error"
	watermarkTrigger        = "watermark"
)

var (
	ErrNoAPIClient     = errors.New("apiagent: no completer")
	ErrSessionNotFound = errors.New("apiagent: session not found")
	ErrSessionClosed   = errors.New("apiagent: the session is closed")
	ErrPromptBusy      = errors.New("apiagent: the session is already prompting")
)

type APIOptions struct {
	Client        Completer
	Accounts      llm.AccountSource
	Models        []string
	Default       string
	MaxTurns      int
	Logger        *slog.Logger
	ContextWindow func(model string) int
	// Now is the clock the prompt-cache TTL is measured with. Nil means
	// time.Now; tests inject one to step past the TTL.
	Now            func() time.Time
	AfterFunc      func(time.Duration, func()) *time.Timer
	CacheRetention func(model string) string
	// CacheTTL reports the idle prompt-cache lifetime configured for a
	// model's provider (spec.Provider.CacheTTL). Zero, or nil, leaves it to
	// the retention.
	CacheTTL func(model string) time.Duration
	// AssumeCache reports whether a model's provider caches prompt prefixes
	// without reporting cached tokens (spec.Provider.PromptCache).
	AssumeCache func(model string) bool
	Dial        func(ctx context.Context, server acp.McpServer, cwd string) (io.ReadCloser, io.WriteCloser, func() error, error)

	// CacheLearner raises each model's cache TTL above the configured one from
	// the idle gaps its requests were seen to survive. Nil keeps the
	// configured TTL.
	CacheLearner *CacheLearner
	// Metrics receives tool, compaction, failover and cache records. API calls
	// are recorded by the llm.Client, never here.
	Metrics metrics.Recorder
	// RunID names the workflow run a session's records are scoped to.
	RunID string

	KeepStaleReads bool
}

type Completer interface {
	Complete(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error)
}

type StreamCompleter interface {
	Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.Delta)) (llm.ChatResponse, error)
}

type agent struct {
	opts    APIOptions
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
	afterFunc      func(time.Duration, func()) *time.Timer
	id             string
	runID          string
	metrics        metrics.Recorder
	cwd            string
	addDirs        []string
	systemPrompt   string
	cacheRetention string
	conn           *acp.Conn
	servers        []*serverConnection
	tools          map[string]toolBinding
	toolList       []llm.ToolSpec
	logger         *slog.Logger
	keepStaleReads bool

	mu          sync.Mutex
	history     []llm.Message
	model       string
	fallbacks   []string
	ledger      *failover.Ledger
	mode        string
	effort      string
	running     bool
	cancelled   bool
	closed      bool
	cancel      context.CancelFunc
	noSteer     atomic.Bool
	calibration contextbudget.Calibration
	// compactionGen grows on every history compaction. The client reads it
	// through the ACP compaction update to re-inject persistent memory.
	compactionGen int
	// cache tracks when the provider prompt cache was last used, so a request
	// that is bound to miss it can trim stale history for free.
	cache promptCache
	// callSeq mints session-scoped monotonic tool-call ids.
	callSeq uint64
}

type toolBinding struct {
	name   string
	server string
	link   *serverConnection
	// parallel is for a tool its server says only reads.
	parallel bool
}

type serverConnection struct {
	name  string
	tools []mcp.Tool
	// redial starts the server again after its connection closed.
	redial func(ctx context.Context) (*mcp.Conn, func() error, error)
	log    *slog.Logger

	// mu guards conn, closer and closed.
	mu     sync.Mutex
	conn   *mcp.Conn
	closer func() error
	closed bool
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

type compactionUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	acp.CompactionUpdate
}

type sessionUpdateEnvelope struct {
	SessionID string `json:"sessionId"`
	Update    any    `json:"update"`
}

func APIStarter(opts APIOptions) acp.Starter {
	return func(ctx context.Context, cfg acp.Config, _ []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		if opts.Client == nil {
			return nil, nil, nil, ErrNoAPIClient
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

func newAgent(opts APIOptions) *agent {
	if opts.AfterFunc == nil {
		opts.AfterFunc = time.AfterFunc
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
	token, err := basepkg.RandomHex(4)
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
			PromptCapabilities: acp.PromptCapabilities{EmbeddedContext: true, Image: true},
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
		afterFunc: a.opts.AfterFunc,
		runID:     a.opts.RunID,
		metrics:   metrics.OrNop(a.opts.Metrics),
		cwd:       p.Cwd,
		addDirs:   append([]string(nil), p.AdditionalDirectories...),
		mode:      modeDefault,
		model:     a.defaultModel(),
		tools:     make(map[string]toolBinding),
		conn:      a.conn,
		logger:    a.log,
		ledger:    failover.NewLedger(nil),

		keepStaleReads: a.opts.KeepStaleReads,
	}
	if meta := p.Meta; meta != nil {
		if meta.Antigravity != nil && meta.Antigravity.SystemPrompt != nil {
			s.systemPrompt = meta.Antigravity.SystemPrompt.Append
		}
		s.cacheRetention = meta.CacheRetention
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
			s.tools[tool.Name] = toolBinding{name: tool.Name, server: server.name, link: server, parallel: tool.Annotations.ReadOnly}
			s.toolList = append(s.toolList, llm.ToolSpec{
				Name:        tool.Name,
				Description: prompt.Content(tool.Description),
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
	s.appendUser(promptText(p.Prompt), promptImages(p.Prompt))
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
		basepkg.IgnoreClosed(clientToAgentR.Close()),
		basepkg.IgnoreClosed(clientToAgentW.Close()),
		basepkg.IgnoreClosed(agentToClientW.Close()),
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
	// The connection lives as long as ctx; start only bounds the handshake.
	connect := func(start context.Context) (*mcp.Conn, []mcp.Tool, func() error, error) {
		r, w, closer, err := dial(ctx, server, cwd)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("mcp server %s: %w", server.Name, err)
		}
		conn := mcp.NewConn(ctx, r, w, mcp.ServerInfo{Name: agentName, Version: agentVersion})
		conn.SetRoots(roots)
		start, cancel := context.WithTimeout(start, mcpTimeout)
		defer cancel()
		if err := conn.Initialize(start); err != nil {
			return nil, nil, nil, errors.Join(fmt.Errorf("mcp server %s: %w", server.Name, err), closer(), conn.Close())
		}
		tools, err := conn.ListTools(start)
		if err != nil {
			return nil, nil, nil, errors.Join(fmt.Errorf("mcp server %s: %w", server.Name, err), closer(), conn.Close())
		}
		return conn, tools, closer, nil
	}
	conn, tools, closer, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	redial := func(start context.Context) (*mcp.Conn, func() error, error) {
		conn, _, closer, err := connect(start)
		return conn, closer, err
	}
	return &serverConnection{name: server.Name, tools: tools, redial: redial, log: a.log, conn: conn, closer: closer}, nil
}
