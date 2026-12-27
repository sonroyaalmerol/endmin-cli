// Package inprocess serves ACP sessions through model APIs in the host process.
package inprocess

import (
	"bytes"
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
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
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
	// compactedToolPlaceholder replaces tool output outside the recent window
	// once the prompt crosses the compaction watermark.
	compactedToolPlaceholder = "[earlier tool output compacted]"
	// defaultContextSize is assumed when a model publishes no context window, so
	// the compaction watermark and the usage gauge still work.
	defaultContextSize = 128_000
	// compactKeepTurns is how many of the newest turns stay verbatim.
	compactKeepTurns = 4
	// compactMinToolBytes keeps short tool output intact: replacing a 40-byte
	// result with a 32-byte placeholder saves nothing and costs cache accuracy.
	compactMinToolBytes = 256
	// compactFramingBytes approximates the JSON framing the wire form adds
	// around one message: role, content and tool_call_id keys plus braces.
	compactFramingBytes = 32
	// compactClipSteps bounds the final clip pass so a pathological history
	// cannot spin.
	compactClipSteps = 64
	// bytesPerToken converts between the byte footprint compaction measures and
	// the token budget the provider reports. It matches llm's prompt rule of
	// thumb so the two packages agree on a prompt's size.
	bytesPerToken = 4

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
	noSteer   atomic.Bool
	// lastPromptTokens is the prompt size of the previous completion. It drives
	// the history watermark: below 80% of the context window the prompt prefix
	// stays byte-identical so the provider cache keeps hitting.
	lastPromptTokens    int64
	lastEstimatedTokens int64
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

func (s *session) appendUser(text string, images []llm.Image) {
	s.mu.Lock()
	s.history = append(s.history, llm.Message{Role: "user", Content: text, Images: images})
	s.mu.Unlock()
}

func (s *session) appendAssistant(content, reasoning string, calls []llm.ToolCall) {
	s.mu.Lock()
	s.history = append(s.history, llm.Message{Role: "assistant", Content: content, Reasoning: reasoning, ToolCalls: slices.Clone(calls)})
	s.mu.Unlock()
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

func (s *session) compactionGeneration() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compactionGen
}

// promptTokens reports the prompt size of the last completion.
func (s *session) promptTokens() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastPromptTokens
}

// recordPromptTokens stores the prompt size that drives the compaction
// watermark. A provider that omits the count still moves the watermark, because
// a zero would otherwise disable compaction for the whole session.
func (s *session) recordPromptTokens(tokens int64) {
	s.mu.Lock()
	estimated := estimatePromptTokens(s.history)
	if tokens <= 0 {
		tokens = estimated
	}
	s.lastPromptTokens = tokens
	s.lastEstimatedTokens = estimated + toolSchemaBytes(s.toolList)/bytesPerToken
	s.mu.Unlock()
}

func (s *session) calibratePromptTokens(estimated int64) int64 {
	if s.lastEstimatedTokens <= 0 || s.lastPromptTokens <= s.lastEstimatedTokens {
		return estimated
	}
	return estimated * s.lastPromptTokens / s.lastEstimatedTokens
}

func (s *session) calibratePromptBudget(tokens int64) int64 {
	if s.lastEstimatedTokens <= 0 || s.lastPromptTokens <= s.lastEstimatedTokens {
		return tokens
	}
	return max(tokens*s.lastEstimatedTokens/s.lastPromptTokens, 1)
}

// compactHistory shrinks the conversation once its prompt passes the 80%
// watermark or a provider rejects the request for exceeding its context window.
// It is deterministic: no model call, no summarisation. Pass 1 truncates old
// tool output in place so the older turns keep their shape; pass 2 drops the
// oldest turn groups when it is still too large; pass 3 clips a single oversized
// blob that survived both. Assistant tool calls and their tool results are
// dropped together so a tool message is never orphaned.
func (s *session) compactHistory(ctx context.Context, size int64, trigger string) []llm.Message {
	s.mu.Lock()
	framing := toolSchemaBytes(s.toolList) / bytesPerToken
	target := max(s.calibratePromptBudget(size/2)-framing, 1)
	messagesBefore := len(s.history)
	tokensBefore := estimatePromptTokens(s.history)
	compacted := compactToolOutput(s.history, recentTurnStart(s.history))
	if estimatePromptTokens(compacted) > target {
		compacted = dropOldTurns(compacted, target)
	}
	compacted = clipOversizedTurns(compacted, target)
	changed := !slices.EqualFunc(compacted, s.history, sameMessage)
	if changed {
		// The generation tells the client that the prompt it injected may be
		// gone. It stays out of the cache key: see cacheKey.
		s.compactionGen++
	}
	generation := s.compactionGen
	s.history = compacted
	tokensAfter := estimatePromptTokens(s.history)
	s.lastPromptTokens = s.calibratePromptTokens(tokensAfter + framing)
	s.lastEstimatedTokens = tokensAfter + framing
	messagesAfter := len(s.history)
	out := slices.Clone(s.history)
	s.mu.Unlock()
	if changed {
		// Tell the client, outside the lock, that the prompt it injected may be
		// gone. ACP cannot rewind a model's context, so the host re-injects the
		// persistent memory on the next prompt or tool result instead.
		if err := s.emit(compactionUpdate{SessionUpdate: acp.UpdateCompaction, CompactionUpdate: acp.CompactionUpdate{Generation: uint64(generation)}}); err != nil && s.logger != nil {
			s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
		}
		s.announceCompaction(ctx, trigger, tokensBefore, tokensAfter, messagesBefore, messagesAfter)
	}
	return out
}

// recentTurnStart returns the index where the verbatim window starts: the
// assistant message that opens the newest turn, or the one that opens the
// compactKeepTurns-th newest turn when the history is long enough. Returning the
// newest turn for a short history is what lets the older tool output of a
// two-turn run be compacted instead of waiting for a fifth turn.
func recentTurnStart(history []llm.Message) int {
	indexes := make([]int, 0, compactKeepTurns)
	for i := len(history) - 1; i >= 0 && len(indexes) < compactKeepTurns; i-- {
		if history[i].Role == "assistant" {
			indexes = append(indexes, i)
		}
	}
	if len(indexes) == 0 {
		return 0
	}
	return indexes[len(indexes)-1]
}

// compactToolOutput replaces tool results before the verbatim window with a
// short placeholder. The message count and every role stay the same, so the
// prefix is still a prefix and the provider cache still matches everything
// before the first placeholder. Output already shorter than the placeholder
// buys nothing and is left alone.
func compactToolOutput(history []llm.Message, recent int) []llm.Message {
	out := slices.Clone(history)
	for i := 0; i < recent && i < len(out); i++ {
		if out[i].Role != "tool" {
			continue
		}
		if len(out[i].Images) == 0 && len(out[i].Content) <= compactMinToolBytes {
			continue
		}
		out[i].Content = compactedToolPlaceholder
		out[i].Images = nil
	}
	return out
}

// dropOldTurns removes the oldest turn groups until the estimate fits target.
// The system prompt at index 0 is preserved, and an assistant message carrying
// tool calls is only dropped together with the tool results that answer it. The
// remaining size is derived incrementally so the walk stays O(n) even on a long
// history, and the budget starts from the full prompt so the system prompt's own
// bytes count against target. The final group is retained: a turn that is alone
// over budget is clipped afterwards rather than dropped, so the model still sees
// what it just asked and answered.
func dropOldTurns(history []llm.Message, target int64) []llm.Message {
	start := 0
	if len(history) > 0 && history[0].Role == "system" {
		start = 1
	}
	groups := turnGroups(history[start:])
	remaining := estimatePromptTokens(history)
	dropped := 0
	for g := 0; g < len(groups)-1 && remaining > target; g++ {
		remaining -= estimatePromptTokens(history[start+dropped : start+dropped+groups[g]])
		dropped += groups[g]
	}
	if dropped == 0 {
		return history
	}
	out := make([]llm.Message, 0, len(history)-dropped)
	out = append(out, history[:start]...)
	out = append(out, history[start+dropped:]...)
	return out
}

// turnGroups returns the size in messages of each turn group, pairing an
// assistant message that requests tools with exactly the tool results that
// answer those ids. Grouping by tool_call_id rather than by adjacency means a
// stray tool message is never folded into a turn that did not ask for it, so
// dropping a group can never orphan a tool_result.
func turnGroups(history []llm.Message) []int {
	groups := make([]int, 0, len(history))
	for i := 0; i < len(history); {
		size := 1
		if ids := callIDs(history[i]); len(ids) > 0 {
			for i+size < len(history) {
				next := history[i+size]
				if next.Role != "tool" || !ids[next.ToolCallID] {
					break
				}
				size++
			}
		}
		groups = append(groups, size)
		i += size
	}
	return groups
}

// callIDs returns the set of tool-call ids one assistant message requested.
func callIDs(message llm.Message) map[string]bool {
	if len(message.ToolCalls) == 0 {
		return nil
	}
	ids := make(map[string]bool, len(message.ToolCalls))
	for _, call := range message.ToolCalls {
		if call.ID != "" {
			ids[call.ID] = true
		}
	}
	return ids
}

// clipOversizedTurns shrinks the largest replayed blob when a single turn alone
// exceeds the budget. dropOldTurns deliberately retains the newest group, so
// without this pass a history whose last tool result is huge would stay over
// budget forever. The loop is bounded so a pathological history cannot spin.
func clipOversizedTurns(history []llm.Message, target int64) []llm.Message {
	out := history
	for range compactClipSteps {
		total := estimatePromptTokens(out)
		if total <= target {
			return out
		}
		index, call, size := largestBlob(out)
		if index < 0 {
			return out
		}
		excess := (total - target) * bytesPerToken
		if size <= excess {
			if size <= compactMinToolBytes {
				return out
			}
			excess = size / 2
		}
		next := clipBlob(out, index, call, excess)
		if sameMessage(next[index], out[index]) {
			return out
		}
		out = next
	}
	return out
}

// largestBlob finds the biggest replayable string in the history: a message
// content or one tool call's arguments. call is -1 when the blob is a content.
func largestBlob(history []llm.Message) (index, call int, size int64) {
	index, call = -1, -1
	for i, message := range history {
		if int64(len(message.Content)) > size {
			index, call, size = i, -1, int64(len(message.Content))
		}
		for j, tool := range message.ToolCalls {
			if len(tool.Arguments) > compactMinArgumentBytes && int64(len(tool.Arguments)) > size {
				index, call, size = i, j, int64(len(tool.Arguments))
			}
		}
	}
	return index, call, size
}

// clipBlob truncates one blob by excess bytes. The tool-call slice is copied
// before it is written because messages are cloned shallowly and the same call
// list may still be held by the caller.
func clipBlob(history []llm.Message, index, call int, excess int64) []llm.Message {
	out := slices.Clone(history)
	message := out[index]
	if call < 0 {
		message.Content = spill.Clip(message.Content, len(message.Content)-int(excess))
		out[index] = message
		return out
	}
	message.ToolCalls = slices.Clone(message.ToolCalls)
	message.ToolCalls[call].Arguments = clipArguments(message.ToolCalls[call].Arguments, len(message.ToolCalls[call].Arguments)-int(excess))
	out[index] = message
	return out
}

// sameMessage reports whether two messages carry the same replayable payload, so
// compaction can tell whether it actually changed anything.
func sameMessage(a, b llm.Message) bool {
	if a.Reasoning != b.Reasoning || len(a.Images) != len(b.Images) || a.Role != b.Role || a.Content != b.Content || a.ToolCallID != b.ToolCallID || a.Name != b.Name || len(a.ToolCalls) != len(b.ToolCalls) {
		return false
	}
	for i, img := range a.Images {
		if img.MediaType != b.Images[i].MediaType || !bytes.Equal(img.Data, b.Images[i].Data) {
			return false
		}
	}
	for i := range a.ToolCalls {
		if a.ToolCalls[i] != b.ToolCalls[i] {
			return false
		}
	}
	return true
}

// estimatePromptBytes returns the byte footprint of a history as the wire form
// sends it, the unit the compaction helpers subtract in. Per-message framing is
// counted because the JSON envelope around a message costs prompt bytes too.
func estimatePromptBytes(history []llm.Message) int64 {
	var total int64
	for _, message := range history {
		total += int64(len(message.Images)*llm.ImagePromptBytes + len(message.Role) + len(message.Content) + len(message.ToolCallID) + len(message.Name) + compactFramingBytes)
		for _, call := range message.ToolCalls {
			total += int64(len(call.ID) + len(call.Name) + len(call.Arguments) + compactFramingBytes)
		}
	}
	return total
}

// toolSchemaBytes returns the byte footprint of the tool list. It is charged
// once per compaction instead of per message because the schema rides along with
// every request but never grows with the history.
func toolSchemaBytes(tools []llm.ToolSpec) int64 {
	var total int64
	for _, tool := range tools {
		total += int64(len(tool.Name) + len(tool.Description.String()) + len(tool.Parameters) + compactFramingBytes)
	}
	return total
}

// estimatePromptTokens approximates the prompt size at four bytes per token,
// the same rule of thumb llm uses for its budget.
func estimatePromptTokens(history []llm.Message) int64 {
	return estimatePromptBytes(history) / 4
}

func (s *session) run(ctx context.Context, opts APIOptions) (acp.StopReason, error) {
	ctx = metrics.WithScope(ctx, metrics.CallScope{RunID: s.runID, SessionID: s.id, Operation: "chat"})
	stalls := progress.NewStall()
	staleTurns := 0
	for turn := 0; opts.MaxTurns <= 0 || turn < opts.MaxTurns; turn++ {
		if err := ctx.Err(); err != nil {
			return s.stopReason(err)
		}
		s.mu.Lock()
		messages := slices.Clone(s.history)
		model := s.model
		effort := s.effort
		tools := slices.Clone(s.toolList)
		s.mu.Unlock()
		size := contextSize(opts.ContextWindow, model)
		sentAt := opts.now()
		gen := s.compactionGeneration()
		// A cold cache rewrites the whole prompt anyway, so stale tool output
		// is dropped before that rewrite rather than after the next one.
		if s.cacheCold(sentAt, model) {
			messages = s.maskColdHistory(ctx, size)
		}
		if overWatermark(s.promptTokens(), size) {
			messages = s.compactHistory(ctx, size, watermarkTrigger)
		}
		response, used, sent, err := s.completeWithFailover(ctx, opts, messages, tools, effort, model)
		if err != nil {
			if ctx.Err() != nil {
				return s.stopReason(err)
			}
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return s.stopReason(err)
		}
		if s.compactionGeneration() != gen {
			stalls.Clear()
			staleTurns = 0
		}
		cacheUsage, _ := llm.ParseUsage(response.Usage)
		usedSize := contextSize(opts.ContextWindow, used)
		expiresAt := s.recordCacheUse(ctx, sentAt, used, s.retention(opts, used), s.cacheFloor(opts, used), opts.assumeCache(used), cacheUsage, usedSize, opts.now(), opts.CacheLearner)
		if usage, ok := parseUsage(response.Usage, sent, tools); ok {
			s.recordPromptTokens(usage.Meta.PromptTokens)
			usage.Size = usedSize
			if !expiresAt.IsZero() {
				// The client cannot see the cache go cold while the session is
				// idle, so it is told when that happens instead.
				usage.Meta.CacheExpiresAt = expiresAt.UnixMilli()
			}
			if err := s.emit(usageUpdate{SessionUpdate: acp.UpdateUsage, UsageUpdate: usage}); err != nil {
				s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
			}
		}
		calls := s.normalizeCalls(response.ToolCalls)
		s.appendAssistant(response.Content, response.Reasoning, calls)
		if len(calls) == 0 {
			if response.FinishReason == "length" {
				return acp.StopMaxTokens, nil
			}
			return acp.StopEndTurn, nil
		}
		// A reply that ran out of tokens ends inside its last call, whose
		// arguments are then incomplete: running it would act on nothing.
		var cut []llm.ToolCall
		if response.FinishReason == "length" {
			calls, cut = calls[:len(calls)-1], calls[len(calls)-1:]
		}
		results := s.callTools(ctx, calls)
		if err := ctx.Err(); err != nil {
			return s.stopReason(err)
		}
		for _, call := range cut {
			s.refuseCut(ctx, call)
		}
		if msgs := s.pullSteering(ctx); len(msgs) > 0 {
			stalls.Clear()
			staleTurns = 0
			for _, msg := range msgs {
				s.appendUser(msg, nil)
				if err := s.emit(messageChunk{SessionUpdate: acp.UpdateUserMessageChunk, Content: acp.TextBlock(msg)}); err != nil {
					s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
				}
			}
		}
		if len(cut) > 0 || len(calls) > 0 && !toolloop.IsWaitOnly(calls) {
			fresh := false
			for i, call := range calls {
				if stalls.Add(call.Name, call.Arguments, results[i].Content) {
					fresh = true
				}
			}
			for _, call := range cut {
				if stalls.Add(call.Name, call.Arguments, cutCallText) {
					fresh = true
				}
			}
			if fresh {
				staleTurns = 0
			} else {
				staleTurns++
				if staleTurns > 1 {
					return acp.StopMaxTurnRequests, nil
				}
				s.appendUser(toolloop.StallNotice, nil)
			}
		}
	}
	return acp.StopMaxTurnRequests, nil
}

func (s *session) pullSteering(ctx context.Context) []string {
	if s.noSteer.Load() || s.conn == nil {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, steerTimeout)
	defer cancel()
	var result acp.TakeSteeringResult
	if err := s.conn.Call(callCtx, acp.MethodTakeSteering, acp.TakeSteeringParams{SessionID: s.id}, &result); err != nil {
		var rpcErr *acp.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == acp.CodeMethodNotFound {
			s.noSteer.Store(true)
			return nil
		}
		s.logger.Debug("apiagent: take steering", "error", err)
		return nil
	}
	return result.Messages
}

type partialCompletionError struct{ err error }

func (e *partialCompletionError) Error() string { return "partial completion" }

func (s *session) completeWithFailover(ctx context.Context, opts APIOptions, messages []llm.Message, tools []llm.ToolSpec, effort, model string) (llm.ChatResponse, string, []llm.Message, error) {
	attempts := make([]failover.Attempt, 0, 1)
	compacted := false
	for {
		provider, id, ok := splitModel(model)
		if !ok {
			return llm.ChatResponse{}, model, messages, fmt.Errorf("the model %q must be provider/model", model)
		}
		request := llm.ChatRequest{
			Provider:        provider,
			Model:           id,
			Messages:        messages,
			Tools:           tools,
			ReasoningEffort: effort,
			// One cache key per session and provider: the system prompt,
			// the tool list and the earlier turns are the prefix the
			// provider can cache.
			CacheKey:       s.cacheKey(provider),
			CacheRetention: s.retention(opts, model),
		}
		var response llm.ChatResponse
		err := failover.WalkAccounts(ctx, failover.AccountWalkOptions{
			Provider: provider,
			Model:    model,
			Source:   opts.Accounts,
			Metrics:  s.recorder(),
			Try: func(attemptCtx context.Context, _ string) error {
				var partial bool
				var completeErr error
				response, partial, completeErr = s.complete(attemptCtx, opts.Client, request)
				if completeErr != nil && partial {
					return &partialCompletionError{err: completeErr}
				}
				return completeErr
			},
			OnSwitch: func(from, to, reason string) {
				s.setAccount(provider, from, to, reason)
			},
		})
		var partialErr *partialCompletionError
		if errors.As(err, &partialErr) {
			return llm.ChatResponse{}, model, messages, partialErr.err
		}
		if err == nil {
			return response, model, messages, nil
		}
		if ctx.Err() != nil {
			return llm.ChatResponse{}, model, messages, err
		}
		kind := failover.Classify(err)
		if kind == failover.None {
			return llm.ChatResponse{}, model, messages, err
		}
		// A context-overflow rejection is our own prompt's fault, not the
		// model's: compact once and retry the same model before benching it.
		if kind == failover.RequestRejected && !compacted && failover.IsContextOverflow(err) {
			compacted = true
			rejected := messages
			messages = s.compactHistory(ctx, contextSize(opts.ContextWindow, model), "overflow")
			if !slices.EqualFunc(messages, rejected, sameMessage) {
				continue
			}
		}
		reason, message := failover.FailureText(err, kind)
		s.ledger.Mark(model, kind, failover.Cooldown(err, kind))
		attempts = append(attempts, failover.Attempt{Model: model, Reason: message})
		next, ok := s.nextFallback()
		if !ok {
			return llm.ChatResponse{}, model, messages, &failover.ExhaustedError{Slot: "model", Attempts: attempts}
		}
		s.switchModel(model, next, reason)
		fromProvider, fromModel := metrics.SplitModelRef(model)
		toProvider, toModel := metrics.SplitModelRef(next)
		s.recorder().RecordFailover(s.scopeContext(ctx), metrics.FailoverRecord{
			FromProvider: fromProvider,
			FromModel:    fromModel,
			ToProvider:   toProvider,
			ToModel:      toModel,
			Reason:       reason,
		})
		model = next
		compacted = false
		size := contextSize(opts.ContextWindow, model)
		if overWatermark(s.calibratedPromptTokens(messages, tools), size) {
			messages = s.compactHistory(ctx, size, watermarkTrigger)
		}
	}
}

func overWatermark(tokens, size int64) bool {
	return tokens*100 >= size*80
}

func (s *session) calibratedPromptTokens(messages []llm.Message, tools []llm.ToolSpec) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calibratePromptTokens(estimatedPromptTokens(messages, tools))
}

// cacheKey scopes the prompt cache key to the session and the provider. It
// deliberately ignores the compaction generation. Providers match a cached
// prefix byte for byte, so an entry for the old prompt can never answer the
// compacted one; the key only routes the request to the machine that holds
// the session's entries. Compaction keeps the system prompt, the tool list and
// every message before the first placeholder unchanged, and a new key would
// send the request away from the cache that still holds them.
func (s *session) cacheKey(provider string) string {
	return fmt.Sprintf("%s:%s", s.id, provider)
}

// switchModel records the model change and tells the client about it.
func (s *session) switchModel(previous, next, reason string) {
	s.setModel(next)
	if err := s.emit(configOptionUpdate{
		SessionUpdate: acp.UpdateConfigOption,
		ConfigOptions: []acp.ConfigOption{{ID: modelConfigID, CurrentValue: next}},
	}); err != nil {
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
	}
	if err := s.emitMessage(fmt.Sprintf("Switched to %s (%s: %s)", next, previous, reason)); err != nil {
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
	}
}

func (s *session) setAccount(provider, from, to, reason string) {
	if err := s.emit(acp.AccountUpdate{
		SessionUpdate: acp.UpdateAccount,
		Provider:      provider,
		Account:       to,
		From:          from,
		Reason:        reason,
	}); err != nil {
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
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
			// Reasoning already reached the client too, so a retry on another
			// model would show two chains of thought for one reply.
			partial = true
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

// callTools runs the calls of one turn, those that only read together, and
// records an answer to each: a call that a cancellation cut off is cancelled.
func (s *session) callTools(ctx context.Context, calls []llm.ToolCall) []llm.Message {
	results := make([]llm.Message, len(calls))
	for i := range calls {
		results[i] = llm.Message{Role: "tool", ToolCallID: calls[i].ID, Content: "cancelled"}
	}
	parallel := func(i int) bool {
		binding, ok := s.tool(calls[i].Name)
		return ok && binding.parallel
	}
	toolloop.RunCalls(len(calls), parallel, func(i int) bool {
		if ctx.Err() != nil {
			return false
		}
		text, images, answered := s.callTool(ctx, calls[i])
		if !answered {
			return false
		}
		results[i].Content, results[i].Images = text, images
		return true
	})
	s.mu.Lock()
	s.history = append(s.history, results...)
	s.mu.Unlock()
	return results
}

// callTool runs one call; answered is false when a cancellation cut it off.
func (s *session) callTool(ctx context.Context, call llm.ToolCall) (text string, images []llm.Image, answered bool) {
	started := time.Now()
	args := json.RawMessage(call.Arguments)
	if len(args) == 0 || !json.Valid(args) || isNullJSON(args) {
		args = json.RawMessage(`{}`)
	}
	binding, ok := s.tool(call.Name)
	if !ok {
		text = "error: unknown tool " + call.Name
		s.recordToolCall(ctx, call, "error", started, text)
		return text, nil, true
	}
	server := binding.server
	ran := call
	name, ranArgs := mcp.Unwrapped(call.Name, args)
	ran.Name, ran.Arguments = name, string(ranArgs)
	title := "mcp_" + server + "_" + name
	kind := toolKind(name)
	input := bridgeInput(server, name, ranArgs)
	if err := s.emit(toolCallUpdate{
		SessionUpdate: acp.UpdateToolCall,
		ToolCallID:    call.ID,
		Title:         title,
		Kind:          kind,
		Status:        acp.ToolStatusInProgress,
		RawInput:      input,
	}); err != nil {
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
	}
	result, err := binding.link.call(ctx, call.Name, args, binding.parallel)
	if err != nil {
		text = "error: " + err.Error()
		s.emitToolResult(call.ID, title, kind, input, text, true)
		s.recordToolCall(ctx, ran, metrics.ToolError, started, text)
		return text, nil, ctx.Err() == nil
	}
	text = spill.Clip(result.Text, toolloop.MaxToolTextBytes)
	s.emitToolResult(call.ID, title, kind, input, text, result.IsError)
	status := metrics.ToolOK
	if result.IsError {
		status = metrics.ToolError
	}
	s.recordToolCall(ctx, ran, status, started, text)
	return text, result.Images, true
}

// refuseCut answers a call the output limit cut off without running it.
func (s *session) refuseCut(ctx context.Context, call llm.ToolCall) {
	binding, _ := s.tool(call.Name)
	title := "mcp_" + binding.server + "_" + call.Name
	s.emitToolResult(call.ID, title, toolKind(call.Name), bridgeInput(binding.server, call.Name, json.RawMessage(`{}`)), cutCallText, true)
	s.recordToolCall(ctx, call, "error", time.Now(), cutCallText)
	s.mu.Lock()
	s.history = append(s.history, llm.Message{Role: "tool", ToolCallID: call.ID, Content: cutCallText})
	s.mu.Unlock()
}

func (s *session) recordToolCall(ctx context.Context, call llm.ToolCall, status string, started time.Time, text string) {
	s.mu.Lock()
	model := s.model
	s.mu.Unlock()
	provider, id := metrics.SplitModelRef(model)
	s.recorder().RecordToolCall(s.scopeContext(ctx), metrics.ToolRecord{
		Name:        call.Name,
		Status:      status,
		Duration:    time.Since(started),
		ResultBytes: int64(len(text)),
		Provider:    provider,
		Model:       id,
		Skill:       toolloop.SkillOf(call.Name, []byte(call.Arguments)),
	})
}

func (s *session) announceCompaction(ctx context.Context, trigger string, before, after int64, messagesBefore, messagesAfter int) {
	s.mu.Lock()
	model := s.model
	s.mu.Unlock()
	provider, id := metrics.SplitModelRef(model)
	s.recorder().RecordCompaction(s.scopeContext(ctx), metrics.CompactionRecord{
		Provider:       provider,
		Model:          id,
		Trigger:        trigger,
		TokensBefore:   before,
		TokensAfter:    after,
		TokensSaved:    max(before-after, 0),
		MessagesBefore: messagesBefore,
		MessagesAfter:  messagesAfter,
	})
}

// recorder tolerates a session built outside newSession, whose metrics stay nil.
func (s *session) recorder() metrics.Recorder {
	return metrics.OrNop(s.metrics)
}

// scopeContext stamps the session's run and id onto the context so records
// emitted from paths outside run still carry them, while keeping any outer
// stage or role.
func (s *session) scopeContext(ctx context.Context) context.Context {
	return metrics.WithScope(ctx, metrics.CallScope{RunID: s.runID, SessionID: s.id})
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
		s.logger.Debug(sessionUpdateLogMessage, errorAttribute, err)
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
	s.stopColdTimer()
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

// promptImages are the images of a prompt, made ready for the model.
func promptImages(blocks []acp.ContentBlock) []llm.Image {
	var out []llm.Image
	for _, block := range blocks {
		if block.Type != "image" {
			continue
		}
		if img, err := llm.DecodeImage(block.MimeType, block.Data); err == nil {
			out = append(out, img)
		}
	}
	return out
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

// normalizeCalls gives every call a session-scoped monotonic id. A provider may
// omit an id or reuse one across turns, and either way the tool_call_id pairing
// of the next request would collide. The ID is always minted, never inherited,
// so a resumed transcript cannot replay an id the session already answered with.
func (s *session) normalizeCalls(calls []llm.ToolCall) []llm.ToolCall {
	out := slices.Clone(calls)
	for i := range out {
		s.callSeq++
		out[i].ID = fmt.Sprintf("%s%d", callIDPrefix, s.callSeq)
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

// contextSize resolves the context window of a model. An unknown window falls
// back to defaultContextSize rather than zero, because a zero disables both the
// compaction watermark and the usage gauge, and every current model carries at
// least 128k.
func contextSize(window func(model string) int, model string) int64 {
	if window == nil {
		return defaultContextSize
	}
	if size := window(model); size > 0 {
		return int64(size)
	}
	return defaultContextSize
}

// parseUsage normalizes a provider usage payload into an ACP usage update. Used
// is the prompt size the provider billed, which is what the client's context
// gauge shows. A payload that reports the completion but omits the prompt count
// falls back to the history estimate so the gauge still moves.
func parseUsage(raw json.RawMessage, messages []llm.Message, tools []llm.ToolSpec) (acp.UsageUpdate, bool) {
	usage, ok := llm.ParseUsage(raw)
	if !ok {
		return acp.UsageUpdate{}, false
	}
	prompt := usage.PromptTokens
	if prompt == 0 {
		prompt = estimatedPromptTokens(messages, tools)
	}
	return acp.UsageUpdate{
		Used: prompt,
		Meta: &acp.UsageMeta{
			PromptTokens:     prompt,
			CompletionTokens: usage.CompletionTokens,
			ReasoningTokens:  usage.ReasoningTokens,
			CacheReadTokens:  usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens,
		},
	}, true
}

// estimatedPromptTokens approximates a prompt at four bytes per token, the rule
// of thumb the rest of the package uses.
func estimatedPromptTokens(messages []llm.Message, tools []llm.ToolSpec) int64 {
	return (estimatePromptBytes(messages) + toolSchemaBytes(tools)) / 4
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
			basepkg.IgnoreClosed(killErr),
			waitErr,
			basepkg.IgnoreClosed(stdin.Close()),
			basepkg.IgnoreClosed(stdout.Close()),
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

// DialStdioMCP connects the host's configured tools using the same handshake,
// deadlines and shutdown path as API sessions.
func DialStdioMCP(ctx context.Context, server acp.McpServer, cwd string, env []string) (*mcp.Conn, []mcp.Tool, func() error, error) {
	a := agent{baseEnv: env}
	s, err := a.dial(ctx, server, cwd, []string{cwd})
	if err != nil {
		return nil, nil, nil, err
	}
	return s.conn, s.tools, s.close, nil
}
