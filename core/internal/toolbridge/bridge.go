package toolbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/endpoint"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/suggest"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const (
	TokenEnv  = "ENDMIN_BRIDGE_TOKEN"
	SocketArg = "--socket"

	logBridge       = "workflow: bridge"
	logBridgeAccept = "workflow: bridge accept"
	fieldError      = "error"
	bridgeReadSize  = 64 * 1024
)

var (
	ErrBridgeToken = errors.New("workflow: bridge token mismatch")
	ErrUnknownTool = errors.New("workflow: unknown bridge tool")
)

type DecideFunc func(ctx context.Context, name string, input map[string]any) (*workflow.Block, map[string]any)

type StageTools interface {
	Describe() adapter.Description
	DriverTools() []string
	DriverBorrows(name string) bool
	DriverOnToolCall(ctx context.Context, name string, input map[string]any) (*workflow.Block, map[string]any)
	DriverExecute(ctx context.Context, name, id string, params json.RawMessage, progress func(string)) (adapter.ToolResult, error)
	WorkspaceTools() []toolloop.Tool
	WorkspaceCallable(name string) bool
	PassthroughTools() map[string]toolloop.Tool
	PassthroughCallable(name string) bool
	ExternalToolSpecs() []mcp.Tool
	ExternalCall(ctx context.Context, name string, args json.RawMessage) (mcp.Result, bool, error)
	ToolKnown(name string) bool
	ToolActive(name string) bool
	InactiveTool(name string) string
	ToolParallel(name string) bool
	ToolReadOnly(name string) bool
	EagerTools() []string
	BridgeToolNames() []string
	CallWorkspace(ctx context.Context, name string, args json.RawMessage, decide DecideFunc) (mcp.Result, error)
	CallPassthrough(ctx context.Context, name string, args json.RawMessage, decide DecideFunc) (mcp.Result, error)
	RecordPolicyBlock(name, reason string)
}

type JobSink interface {
	Jobs() *JobTable
	CallBudget() time.Duration
	MaxJobWaits() int
	NewID() string
	Spawn(func()) bool
	VitalSign()
	JobContext(ctx context.Context) (context.Context, context.CancelFunc, func() bool)
	WatchModel(ctx context.Context, tool string, args json.RawMessage, note *string) func()
	Gate() *modelio.Gate
	Steered() <-chan struct{}
	SetTerminate()
	TakeSteering(sessionID string) []string
	TakeTyped(sessionID string) []string
	FinishJob(job, tool string, result mcp.Result)
	// TakeFinishedJob takes the result of a job that finished in the
	// background and waits to reach the agent as a message.
	TakeFinishedJob(job string) (mcp.Result, bool)
	SessionID() string
	PastEnd() (string, bool)
}

type Host interface {
	StageTools
	JobSink
	Log() *slog.Logger
	BridgeCommand() (path string, args, env []string)
	EmitBridgeReject(reason string)
	EmitToolImages(tool string, images []llm.Image)
	Ledger() *edit.Ledger
	Hindsight() *hindsight.Engine
	Hook(ctx context.Context, event, name string, args json.RawMessage, failed bool) error
	APISession() bool
	ObserveResult(name string) func(string, bool)
	RecordTool(name string, args []byte, failed bool, started time.Time, resultBytes int)
	MemoryReminder(tool string, args json.RawMessage) string
	Fit(ctx context.Context, source string, result mcp.Result) mcp.Result
}

type Bridge struct {
	host  Host
	name  string
	tools mcp.Handler
	*endpoint.Endpoint
	once   sync.Once
	wg     sync.WaitGroup
	hangUp context.CancelFunc
	defers bool
}

func NewBridge(ctx context.Context, host Host, name string, tools mcp.Handler) (*Bridge, error) {
	return newBridge(ctx, &Bridge{host: host, name: name, tools: tools})
}

func NewSessionBridge(ctx context.Context, host Host, name string, tools mcp.Handler) (*Bridge, error) {
	return newBridge(ctx, &Bridge{host: host, name: name, tools: tools, defers: true})
}

func newBridge(ctx context.Context, b *Bridge) (*Bridge, error) {
	listener, err := endpoint.Listen()
	if err != nil {
		return nil, err
	}
	b.Endpoint = listener
	ctx, b.hangUp = context.WithCancel(ctx)
	b.wg.Go(func() {
		b.serve(ctx)
	})
	return b, nil
}

func (b *Bridge) serve(ctx context.Context) {
	for {
		conn, err := b.Accept()
		if err != nil {
			if acceptErr := base.IgnoreClosed(err); acceptErr != nil {
				b.host.Log().Debug(logBridgeAccept, fieldError, acceptErr)
			}
			return
		}
		b.wg.Go(func() {
			b.handle(ctx, conn)
		})
	}
}

func (b *Bridge) handle(ctx context.Context, conn net.Conn) {
	stop := context.AfterFunc(ctx, func() {
		if err := base.IgnoreClosed(conn.Close()); err != nil {
			b.host.Log().Debug(logBridge, fieldError, err)
		}
	})
	defer stop()
	defer func() {
		if err := base.IgnoreClosed(conn.Close()); err != nil {
			b.host.Log().Debug(logBridge, fieldError, err)
		}
	}()
	reader := bufio.NewReaderSize(conn, bridgeReadSize)
	line, err := reader.ReadString('\n')
	if err != nil {
		b.host.Log().Debug(logBridge, fieldError, err)
		return
	}
	token, scope, scoped := strings.Cut(strings.TrimSpace(line), ":")
	stage := -1
	if scoped {
		stage, err = strconv.Atoi(scope)
	}
	if token != b.Token || err != nil || scoped && !workflow.ValidStage(stage) {
		b.host.EmitBridgeReject(ErrBridgeToken.Error())
		return
	}
	handler := b.ForStage(stage)
	if err := mcp.Serve(ctx, reader, conn, handler, mcp.ServerInfo{Name: "endmin", Version: "1"}); err != nil && !errors.Is(err, io.EOF) {
		b.host.Log().Debug(logBridge, fieldError, err)
	}
}

func (b *Bridge) Server() acp.McpServer {
	return b.StageServer(-1)
}

func (b *Bridge) StageServer(stage int) acp.McpServer {
	token := b.Token
	if workflow.ValidStage(stage) {
		token += ":" + strconv.Itoa(stage)
	}
	path, args, env := b.host.BridgeCommand()
	args = append([]string(nil), args...)
	args = append(args, SocketArg, b.Path)
	vars := []acp.EnvVar{{Name: TokenEnv, Value: token}}
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		vars = append(vars, acp.EnvVar{Name: name, Value: value})
	}
	return acp.McpServer{Name: b.name, Command: path, Args: args, Env: vars}
}

func (b *Bridge) Close(ctx context.Context) error {
	var err error
	b.once.Do(func() {
		b.hangUp()
		err = errors.Join(err, b.Endpoint.Close())
		done := make(chan struct{})
		go func() {
			b.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
			err = errors.Join(err, ctx.Err())
		}
	})
	return err
}

type stageHandler struct {
	mcp.Handler
	host  Host
	stage int
}

func (b *Bridge) ForStage(stage int) mcp.Handler {
	tools := b.tools
	if workflow.ValidStage(stage) {
		tools = &stageHandler{Handler: tools, host: b.host, stage: stage}
	}
	if b.defers {
		return deferring(tools, b.host)
	}
	return tools
}

func (s *stageHandler) Parallel(name string) bool { return mcp.RunsParallel(s.Handler, name) }

func (s *stageHandler) ReadOnly(name string) bool { return mcp.ReadsOnly(s.Handler, name) }

func (s *stageHandler) Tools() []mcp.Tool {
	offered := coding.StageTools(s.stage)
	tools := s.Handler.Tools()
	tools = slices.DeleteFunc(tools, func(tool mcp.Tool) bool {
		name := policy.WorkspaceCanonical(tool.Name)
		if name == WaitToolName || s.host.DriverBorrows(name) {
			return false
		}
		return !slices.Contains(offered, name)
	})
	if schema, ok := coding.HandoffSchema(s.stage); ok {
		for i := range tools {
			if tools[i].Name == coding.ToolWorkflowHandoff {
				tools[i].InputSchema = schema
				break
			}
		}
	}
	return tools
}

type Handler struct {
	host     Host
	deciding sync.Mutex
	schemas  sync.Map

	tracking sync.Mutex
	tracked  string
	calls    *suggest.Tracker
}

func (b *Handler) tracker(session string) *suggest.Tracker {
	b.tracking.Lock()
	defer b.tracking.Unlock()
	if b.calls == nil || b.tracked != session {
		b.tracked, b.calls = session, new(suggest.Tracker)
	}
	return b.calls
}

func (b *Handler) offers(name string) bool { return slices.Contains(b.host.DriverTools(), name) }

func NewHandler(host Host) *Handler {
	return &Handler{host: host}
}

func (b *Handler) Parallel(name string) bool {
	if name == WaitToolName {
		return true
	}
	return b.host.ToolParallel(name)
}

func (b *Handler) ReadOnly(name string) bool {
	if name == WaitToolName {
		return true
	}
	return b.host.ToolReadOnly(name)
}

func (b *Handler) decide(ctx context.Context, name string, input map[string]any) (*workflow.Block, map[string]any) {
	b.deciding.Lock()
	defer b.deciding.Unlock()
	return b.host.DriverOnToolCall(ctx, name, input)
}

type gatedTools struct {
	mcp.Handler
	gate     *modelio.Gate
	patience func() time.Duration
}

func NewGated(handler mcp.Handler, gate *modelio.Gate, patience func() time.Duration) mcp.Handler {
	return &gatedTools{Handler: handler, gate: gate, patience: patience}
}

func (g *gatedTools) Parallel(name string) bool { return mcp.RunsParallel(g.Handler, name) }

func (g *gatedTools) ReadOnly(name string) bool { return mcp.ReadsOnly(g.Handler, name) }

func (g *gatedTools) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	source := toolloop.CallSource(name, args)
	var report func(string)
	if progress != nil {
		report = func(text string) {
			progress(g.gate.ToModel(ctx, modelio.Input{Source: source, Text: text, Urgent: true}))
		}
	}
	result, err := g.Handler.Call(ctx, name, args, report)
	ctx, cancel := context.WithTimeout(ctx, g.patience())
	defer cancel()
	result.Text = g.gate.ToModel(ctx, modelio.Input{ToolResult: true, Source: source, Text: result.Text})
	return result, g.gate.Err(ctx, source, err)
}

func (b *Handler) Tools() []mcp.Tool {
	desc := b.host.Describe()
	exposed := b.host.DriverTools()
	specs := make(map[string]mcp.Tool, len(desc.Tools))
	for _, spec := range desc.Tools {
		if !slices.Contains(exposed, spec.Name) {
			continue
		}
		specs[spec.Name] = mcp.Tool{Name: spec.Name, Description: spec.Description.String(), InputSchema: spec.Parameters}
	}
	known := func(name string) bool { return b.host.ToolKnown(policy.WorkspaceCanonical(name)) }
	for _, tool := range b.host.WorkspaceTools() {
		if !known(tool.Name) {
			continue
		}
		tool = toolloop.FitDescription(tool, known)
		specs[tool.Name] = mcp.Tool{Name: tool.Name, Description: tool.Description.String(), InputSchema: tool.Parameters}
	}
	for name, tool := range b.host.PassthroughTools() {
		specs[name] = mcp.Tool{Name: name, Description: tool.Description.String(), InputSchema: tool.Parameters}
	}
	specs[WaitToolName] = waitTool()
	names := b.host.BridgeToolNames()
	eager := b.host.EagerTools()
	tools := make([]mcp.Tool, 0, len(names))
	for _, name := range names {
		if spec, ok := specs[name]; ok {
			spec.Meta.AlwaysLoad = slices.Contains(eager, name)
			tools = append(tools, spec)
			b.schemas.Store(name, spec.InputSchema)
		}
	}
	for _, ext := range b.host.ExternalToolSpecs() {
		tools = append(tools, ext)
	}
	return tools
}

func (b *Handler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	if ledger := b.host.Ledger(); ledger != nil {
		ctx = edit.With(ctx, ledger)
	}
	args = b.fitted(name, args)
	engine := b.host.Hindsight()
	session := b.host.SessionID()
	var notes []string
	if engine != nil {
		verdict := engine.Check(session, name, args)
		if verdict.Refuse {
			return mcp.Result{IsError: true, Text: strings.Join(verdict.Notes, "\n")}, nil
		}
		notes = verdict.Notes
	}
	if err := b.host.Hook(ctx, "PreToolUse", name, args, false); err != nil {
		return mcp.Result{IsError: true, Text: err.Error()}, nil
	}
	started := time.Now()
	result, err := b.call(ctx, name, args, progress)
	if !b.host.APISession() {
		b.host.RecordTool(name, args, err != nil || result.IsError, started, len(result.Text))
	}
	if hookErr := b.host.Hook(ctx, "PostToolUse", name, args, err != nil || result.IsError); hookErr != nil {
		b.host.Log().Warn("post-tool hook", fieldError, hookErr)
	}
	if err != nil {
		return result, err
	}
	if engine != nil {
		notes = append(notes, engine.Observe(session, name, args, result.Text, result.IsError)...)
		if saveErr := engine.TakeErr(); saveErr != nil {
			b.host.Log().Warn("hindsight: save rules", fieldError, saveErr)
		}
	}
	if len(result.Images) > 0 {
		b.host.EmitToolImages(name, result.Images)
	}
	if !result.IsError {
		if advice := b.tracker(session).After(policy.WorkspaceCanonical(name), args, b.offers); advice != "" {
			notes = append(notes, advice)
		}
	}
	if len(notes) > 0 {
		result.Text += "\n\n" + hindsight.Block(notes)
	}
	if memory := b.host.MemoryReminder(name, args); memory != "" {
		result.Text += "\n\n" + memory
	}
	return b.host.Fit(ctx, toolloop.CallSource(name, args), b.withSteering(result)), nil
}

func (b *Handler) call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	if text, ended := b.host.PastEnd(); ended {
		return mcp.Result{IsError: true, Text: text}, nil
	}
	if res, busy := b.Busy(name); busy {
		return res, nil
	}
	if res, found, err := b.host.ExternalCall(ctx, name, args); found {
		return res, err
	}
	if name == coding.ToolWorkflowHandoff {
		if texts := b.host.TakeTyped(b.host.SessionID()); len(texts) > 0 {
			return mcp.Result{IsError: true, Text: fmt.Sprintf(handoffHeldFmt, strings.Join(texts, "\n\n"))}, nil
		}
	}
	if name == WaitToolName {
		return b.wait(ctx, args, progress)
	}
	if b.host.WorkspaceCallable(name) {
		if name == toolloop.RunScriptToolName {
			ctx = toolloop.WithScriptHost(ctx, b.scriptCall)
		}
		return b.within(ctx, name, args, func(ctx context.Context) (mcp.Result, error) {
			return b.host.CallWorkspace(ctx, name, args, b.decide)
		})
	}
	if b.host.PassthroughCallable(name) {
		return b.within(ctx, name, args, func(ctx context.Context) (mcp.Result, error) {
			return b.host.CallPassthrough(ctx, name, args, b.decide)
		})
	}
	if !slices.Contains(b.host.DriverTools(), name) {
		return mcp.Result{}, fmt.Errorf("%w: %s", ErrUnknownTool, name)
	}
	params, background, refusal := b.admit(ctx, name, args)
	if refusal != nil {
		return *refusal, nil
	}
	if progress == nil {
		progress = func(string) {}
	}
	mode := jobAwait
	if background && b.Parallel(name) {
		mode = jobBackground
	}
	job, err := b.startJob(ctx, name, params, mode, progress)
	if err != nil {
		return mcp.Result{}, err
	}
	if mode == jobBackground {
		return b.Detach(job), nil
	}
	return b.Await(ctx, job)
}

func (b *Handler) admit(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, bool, *mcp.Result) {
	refuse := func(text string) (json.RawMessage, bool, *mcp.Result) {
		return nil, false, &mcp.Result{IsError: true, Text: text}
	}
	if !b.host.ToolActive(name) {
		text := b.host.InactiveTool(name)
		b.host.RecordPolicyBlock(name, text)
		return refuse(text)
	}
	input, err := policy.DecodeInput(args)
	if err != nil {
		return refuse("invalid arguments: " + err.Error())
	}
	block, rewritten := b.decide(ctx, name, input)
	if block != nil && block.Block {
		b.host.RecordPolicyBlock(name, block.Reason)
		return refuse(block.Reason)
	}
	background, _ := input[BackgroundParam].(bool)
	if rewritten == nil {
		return args, background, nil
	}
	params, err := json.Marshal(rewritten)
	if err != nil {
		return refuse("invalid arguments: " + err.Error())
	}
	return params, background, nil
}

func (b *Handler) fitted(name string, args json.RawMessage) json.RawMessage {
	schema, ok := b.schemas.Load(name)
	if !ok {
		b.Tools()
		schema, _ = b.schemas.LoadOrStore(name, json.RawMessage(nil))
	}
	return edit.Fit(args, schema.(json.RawMessage))
}

func (b *Handler) scriptCall(ctx context.Context, name string, args json.RawMessage) (string, int, error) {
	args = b.fitted(name, args)
	if engine := b.host.Hindsight(); engine != nil {
		if verdict := engine.Check(b.host.SessionID(), name, args); verdict.Refuse {
			return "", 1, errors.New(strings.Join(verdict.Notes, "\n"))
		}
	}
	if err := b.host.Hook(ctx, "PreToolUse", name, args, false); err != nil {
		return "", 1, err
	}
	result, err := b.sessionTool(ctx, name, args)
	if hookErr := b.host.Hook(ctx, "PostToolUse", name, args, err != nil || result.IsError); hookErr != nil {
		b.host.Log().Warn("post-tool hook", fieldError, hookErr)
	}
	source := toolloop.CallSource(name, args)
	text := b.host.Gate().ToModel(ctx, modelio.Input{ToolResult: true, Source: source, Text: result.Text})
	toolloop.ScreenScriptDiagnostics(ctx, func(diagnostics string) string {
		return b.host.Gate().ToModel(ctx, modelio.Input{ToolResult: true, Source: source, Text: diagnostics})
	})
	if err = b.host.Gate().Err(ctx, source, err); err != nil {
		return "", 1, err
	}
	if result.IsError {
		return "", 1, errors.New(text)
	}
	return text, 0, nil
}

func (b *Handler) sessionTool(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error) {
	if b.host.WorkspaceCallable(name) {
		return b.host.CallWorkspace(ctx, name, args, b.decide)
	}
	if !slices.Contains(b.host.DriverTools(), name) {
		return mcp.Result{}, fmt.Errorf("%w: %s", ErrUnknownTool, name)
	}
	params, _, refusal := b.admit(ctx, name, args)
	if refusal != nil {
		return *refusal, nil
	}
	result, err := b.host.DriverExecute(ctx, name, b.host.NewID(), params, func(string) {})
	return mcp.Result{Text: result.Text, IsError: result.IsError}, err
}

func RunBridge(ctx context.Context, socketPath, token string, stdin io.Reader, stdout io.Writer) (err error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, base.BridgeNetwork(socketPath), socketPath)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, func() error {
		return base.IgnoreClosed(conn.Close())
	})
	if _, err := fmt.Fprintf(conn, "%s\n", token); err != nil {
		return err
	}
	copyErrCh := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(conn, stdin)
		var closeWriteErr error
		if closer, ok := conn.(interface{ CloseWrite() error }); ok {
			closeWriteErr = closer.CloseWrite()
		}
		copyErrCh <- errors.Join(copyErr, closeWriteErr)
	}()
	var wg sync.WaitGroup
	done := make(chan error, 1)
	wg.Go(func() {
		_, copyErr := io.Copy(stdout, conn)
		done <- copyErr
	})
	select {
	case copyErr := <-done:
		err = copyErr
	case <-ctx.Done():
		err = ctx.Err()
		if closeErr := base.IgnoreClosed(conn.Close()); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
		wg.Wait()
	}
	select {
	case copyErr := <-copyErrCh:
		err = errors.Join(err, base.IgnoreClosed(copyErr))
	default:
	}
	return err
}
