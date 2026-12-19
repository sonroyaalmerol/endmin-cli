package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"

	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
)

// closeListener releases the listener and, on Unix, the private directory that
// held the socket inode. Loopback TCP bridges have no directory of their own.
func (b *bridge) closeListener() error {
	var err error
	if b.ln != nil {
		err = errors.Join(err, base.IgnoreClosed(b.ln.Close()))
	}
	if b.dir != "" {
		err = errors.Join(err, os.RemoveAll(b.dir))
	}
	return err
}

// bridge serves tools to an agent process, which reaches them through the
// mcp-bridge subcommand and a private socket.
type bridge struct {
	host  *Host
	name  string // the MCP server's name, as the agent knows it
	tools mcp.Handler
	dir   string
	path  string
	token string
	ln    net.Listener
	once  sync.Once
	wg    sync.WaitGroup
	// hangUp ends the connections: an agent keeps its own open for as long as
	// it lives, and close must not wait for that.
	hangUp context.CancelFunc
}

func newBridge(ctx context.Context, host *Host, name string, tools mcp.Handler) (*bridge, error) {
	b, err := listenBridge()
	if err != nil {
		return nil, err
	}
	b.host, b.name, b.tools = host, name, tools
	ctx, b.hangUp = context.WithCancel(ctx)
	b.wg.Go(func() {
		b.serve(ctx)
	})
	return b, nil
}

func (b *bridge) serve(ctx context.Context) {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			if acceptErr := base.IgnoreClosed(err); acceptErr != nil {
				b.host.log.Debug("workflow: bridge accept", "error", acceptErr)
			}
			return
		}
		b.wg.Go(func() {
			b.handle(ctx, conn)
		})
	}
}

func (b *bridge) handle(ctx context.Context, conn net.Conn) {
	stop := context.AfterFunc(ctx, func() {
		if err := base.IgnoreClosed(conn.Close()); err != nil {
			b.host.log.Debug("workflow: bridge", "error", err)
		}
	})
	defer stop()
	defer func() {
		if err := base.IgnoreClosed(conn.Close()); err != nil {
			b.host.log.Debug("workflow: bridge", "error", err)
		}
	}()
	reader := bufio.NewReaderSize(conn, 64*1024)
	line, err := reader.ReadString('\n')
	if err != nil {
		b.host.log.Debug("workflow: bridge", "error", err)
		return
	}
	token, scope, scoped := strings.Cut(strings.TrimSpace(line), ":")
	stage := -1
	if scoped {
		stage, err = strconv.Atoi(scope)
	}
	if token != b.token || err != nil || scoped && !workflow.ValidStage(stage) {
		b.host.emit(EventBridgeReject, "", map[string]any{"reason": ErrBridgeToken.Error()})
		return
	}
	handler := b.forStage(stage)
	if err := mcp.Serve(ctx, reader, conn, handler, mcp.ServerInfo{Name: "endmin-cli", Version: "1"}); err != nil && !errors.Is(err, io.EOF) {
		b.host.log.Debug("workflow: bridge", "error", err)
	}
}

func (b *bridge) server() acp.McpServer {
	return b.stageServer(-1)
}

// Discovery can precede the session swap. Carry the incoming stage on the
// private bridge connection so concurrent sessions get independent lists.
// The stage only narrows discovery. Call permissions still use the live host.
func (b *bridge) stageServer(stage int) acp.McpServer {
	token := b.token
	if workflow.ValidStage(stage) {
		token += ":" + strconv.Itoa(stage)
	}
	command := b.host.opts.BridgeCommand
	args := append([]string(nil), command.Args...)
	args = append(args, BridgeSocketArg, b.path)
	env := []acp.EnvVar{{Name: BridgeTokenEnv, Value: token}}
	for _, entry := range command.Env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		env = append(env, acp.EnvVar{Name: name, Value: value})
	}
	return acp.McpServer{Name: b.name, Command: command.Path, Args: args, Env: env}
}

func (b *bridge) close(ctx context.Context) error {
	var err error
	b.once.Do(func() {
		b.hangUp()
		err = errors.Join(err, b.closeListener())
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
	host  *Host
	stage int
}

func (b *bridge) forStage(stage int) mcp.Handler {
	if !workflow.ValidStage(stage) {
		return b.tools
	}
	return &stageHandler{Handler: b.tools, host: b.host, stage: stage}
}

func (s *stageHandler) Parallel(name string) bool { return mcp.RunsParallel(s.Handler, name) }

func (s *stageHandler) Tools() []mcp.Tool {
	offered := coding.StageTools(s.stage)
	tools := s.Handler.Tools()
	return slices.DeleteFunc(tools, func(tool mcp.Tool) bool {
		name := workspaceCanonical(tool.Name)
		if name == WaitToolName || s.host.driver.borrows(name) {
			return false
		}
		// Execute inherits the base tools and extensions, except starting another run.
		if s.stage == workflow.StageExecute {
			return name == coding.ToolWorkflowStart
		}
		return !slices.Contains(offered, name)
	})
}

type bridgeHandler struct {
	host *Host
	// deciding keeps the workflow's decisions on calls one at a time.
	deciding sync.Mutex
	// schemas are the arguments of the tools last listed, by name.
	schemas sync.Map
}

func (b *bridgeHandler) Parallel(name string) bool {
	if name == WaitToolName {
		return true
	}
	if workspaceCallable(name) {
		set, ok := b.host.cwdWorkspace()
		return ok && set.index[name].Parallel
	}
	if tool, ok := b.host.passthrough[name]; ok {
		return tool.Parallel
	}
	return b.host.driver.runsParallel(name)
}

func (b *bridgeHandler) decide(ctx context.Context, name string, input map[string]any) (*workflow.Block, map[string]any) {
	b.deciding.Lock()
	defer b.deciding.Unlock()
	return b.host.driver.OnToolCall(ctx, adapter.ToolCallEvent{ToolName: name, Input: input})
}

// toolHandler is the bridge's side of every tool call: the tools behind the
// gate to the model.
func (h *Host) toolHandler() mcp.Handler {
	return &gatedTools{Handler: &bridgeHandler{host: h}, gate: h.toModel, patience: h.callBudgetValue}
}

// gatedTools passes everything a tool call returns through a gate.
type gatedTools struct {
	mcp.Handler
	gate *modelio.Gate
	// patience is how long an agent waits for a call. A middleware that is
	// still waiting for the user then has to do without the answer.
	patience func() time.Duration
}

func (g *gatedTools) Parallel(name string) bool { return mcp.RunsParallel(g.Handler, name) }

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
	result.Text = g.gate.ToModel(ctx, modelio.Input{Source: source, Text: result.Text})
	return result, g.gate.Err(ctx, source, err)
}

func (b *bridgeHandler) Tools() []mcp.Tool {
	desc := b.host.describe()
	exposed := b.host.driver.tools()
	specs := make(map[string]mcp.Tool, len(desc.Tools)+len(WorkspaceToolNames)+len(PassthroughToolNames))
	for _, spec := range desc.Tools {
		if !slices.Contains(exposed, spec.Name) {
			continue
		}
		specs[spec.Name] = mcp.Tool{Name: spec.Name, Description: spec.Description, InputSchema: spec.Parameters}
	}
	if set, ok := b.host.cwdWorkspace(); ok {
		for _, tool := range set.tools {
			// A type that never uses a workspace tool, such as ops and its
			// shell, does not offer it only to refuse the call.
			if !b.host.toolKnown(workspaceCanonical(tool.Name)) {
				continue
			}
			specs[tool.Name] = mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Parameters}
		}
	}
	for name, tool := range b.host.passthrough {
		specs[name] = mcp.Tool{Name: name, Description: tool.Description, InputSchema: tool.Parameters}
	}
	specs[WaitToolName] = waitTool()
	names := BridgeToolNames()
	tools := make([]mcp.Tool, 0, len(names))
	for _, name := range names {
		if spec, ok := specs[name]; ok {
			spec.Meta.AlwaysLoad = slices.Contains(eagerToolNames, name)
			tools = append(tools, spec)
			b.schemas.Store(name, spec.InputSchema)
		}
	}
	for _, ext := range b.host.harness.tools {
		tools = append(tools, ext.spec)
	}
	return tools
}

func (b *bridgeHandler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	if ledger := b.host.files.Load(); ledger != nil {
		ctx = edit.With(ctx, ledger)
	}
	if schema, ok := b.schemas.Load(name); ok {
		args = edit.Fit(args, schema.(json.RawMessage))
	}
	engine := b.host.hindsightEngine()
	session := b.host.SessionID()
	var notes []string
	if engine != nil {
		verdict := engine.Check(session, name, args)
		if verdict.Refuse {
			return mcp.Result{IsError: true, Text: strings.Join(verdict.Notes, "\n")}, nil
		}
		notes = verdict.Notes
	}
	if err := b.host.hook(ctx, "PreToolUse", name, args, false); err != nil {
		return mcp.Result{IsError: true, Text: err.Error()}, nil
	}
	started := time.Now()
	result, err := b.call(ctx, name, args, progress)
	// An API session records its calls itself, as it makes them.
	if !b.host.apiSession() {
		b.host.recordTool(name, args, err != nil || result.IsError, started, len(result.Text))
	}
	if hookErr := b.host.hook(ctx, "PostToolUse", name, args, err != nil || result.IsError); hookErr != nil {
		b.host.log.Warn("post-tool hook", "error", hookErr)
	}
	if err != nil {
		return result, err
	}
	if engine != nil {
		notes = append(notes, engine.Observe(session, name, args, result.Text, result.IsError)...)
		if saveErr := engine.TakeErr(); saveErr != nil {
			b.host.log.Warn("hindsight: save rules", "error", saveErr)
		}
	}
	if len(result.Images) > 0 {
		b.host.emit(EventToolImages, b.host.SessionID(), toolImages(name, result.Images))
	}
	if len(notes) > 0 {
		result.Text += "\n\n<hindsight>\n" + strings.Join(notes, "\n") + "\n</hindsight>"
	}
	if memory := b.host.memoryReminder(b.host.agentSession(), name, args); memory != "" {
		result.Text += "\n\n" + memory
	}
	return b.host.fit(b.withSteering(result)), nil
}

func (b *bridgeHandler) call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	if text, ended := b.host.pastEnd(); ended {
		return mcp.Result{IsError: true, Text: text}, nil
	}
	if res, busy := b.busy(name); busy {
		return res, nil
	}
	for _, ext := range b.host.harness.tools {
		if ext.spec.Name == name {
			callCtx, cancel := context.WithTimeout(ctx, b.host.callBudgetValue())
			defer cancel()
			return ext.conn.CallTool(callCtx, ext.remote, args)
		}
	}
	if name == coding.ToolWorkflowHandoff {
		// A stage does not end before it heard what the user wrote meanwhile.
		if texts := b.host.takeTyped(b.host.SessionID()); len(texts) > 0 {
			return mcp.Result{IsError: true, Text: fmt.Sprintf(handoffHeldFmt, strings.Join(texts, "\n\n"))}, nil
		}
	}
	if name == WaitToolName {
		return b.wait(ctx, args, progress)
	}
	if workspaceCallable(name) {
		return b.callWorkspace(ctx, name, args)
	}
	if slices.Contains(PassthroughToolNames, name) {
		return b.callPassthrough(ctx, name, args)
	}
	if !slices.Contains(b.host.driver.tools(), name) {
		return mcp.Result{}, fmt.Errorf("%w: %s", ErrUnknownTool, name)
	}
	if !b.host.toolActive(name) {
		text := b.host.inactiveTool(name)
		b.host.recordEvent(metrics.EventPolicyBlock, name, text)
		return mcp.Result{IsError: true, Text: text}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	block, rewritten := b.decide(ctx, name, input)
	if block != nil && block.Block {
		b.host.recordEvent(metrics.EventPolicyBlock, name, block.Reason)
		return mcp.Result{IsError: true, Text: block.Reason}, nil
	}
	params := args
	if rewritten != nil {
		encoded, err := json.Marshal(rewritten)
		if err != nil {
			return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
		}
		params = encoded
	}
	if progress == nil {
		progress = func(string) {}
	}
	background, _ := input[backgroundParam].(bool)
	return b.startJob(ctx, name, params, background && b.Parallel(name), progress)
}

func RunBridge(ctx context.Context, socketPath, token string, stdin io.Reader, stdout io.Writer) (err error) {
	if ctx == nil {
		return ErrNilContext
	}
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
