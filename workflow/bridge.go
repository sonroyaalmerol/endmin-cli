package workflow

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
	"github.com/sonroyaalmerol/endmin-cli/internal/idgen"
)

const bridgeDirPattern = "endmin-cli-bridge-"

type bridge struct {
	host  *Host
	dir   string
	path  string
	token string
	ln    net.Listener
	once  sync.Once
	wg    sync.WaitGroup
}

func newBridge(ctx context.Context, host *Host) (*bridge, error) {
	dir, err := os.MkdirTemp("", bridgeDirPattern)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	token, err := idgen.RandomHex(16)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	path := filepath.Join(dir, "bridge.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	b := &bridge{host: host, dir: dir, path: path, token: token, ln: ln}
	b.wg.Go(func() {
		b.serve(ctx)
	})
	return b, nil
}

func (b *bridge) serve(ctx context.Context) {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			if acceptErr := errs.IgnoreClosed(err); acceptErr != nil {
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
		if err := errs.IgnoreClosed(conn.Close()); err != nil {
			b.host.log.Debug("workflow: bridge", "error", err)
		}
	})
	defer stop()
	defer func() {
		if err := errs.IgnoreClosed(conn.Close()); err != nil {
			b.host.log.Debug("workflow: bridge", "error", err)
		}
	}()
	reader := bufio.NewReaderSize(conn, 64*1024)
	line, err := reader.ReadString('\n')
	if err != nil {
		b.host.log.Debug("workflow: bridge", "error", err)
		return
	}
	if strings.TrimSpace(line) != b.token {
		b.host.emit(EventBridgeReject, "", map[string]any{"reason": ErrBridgeToken.Error()})
		return
	}
	handler := &bridgeHandler{host: b.host}
	if err := endmin.MCPServe(ctx, reader, conn, handler, endmin.MCPServerInfo{Name: "endmin-cli", Version: "1"}); err != nil && !errors.Is(err, io.EOF) {
		b.host.log.Debug("workflow: bridge", "error", err)
	}
}

func (b *bridge) server() acp.McpServer {
	command := b.host.opts.BridgeCommand
	args := append([]string(nil), command.Args...)
	args = append(args, BridgeSocketArg, b.path)
	env := []acp.EnvVar{{Name: BridgeTokenEnv, Value: b.token}}
	for _, entry := range command.Env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		env = append(env, acp.EnvVar{Name: name, Value: value})
	}
	return acp.McpServer{Name: BridgeServerURL, Command: command.Path, Args: args, Env: env}
}

func (b *bridge) close(ctx context.Context) error {
	var err error
	b.once.Do(func() {
		if b.ln != nil {
			err = errors.Join(err, errs.IgnoreClosed(b.ln.Close()))
		}
		err = errors.Join(err, os.RemoveAll(b.dir))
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

type bridgeHandler struct {
	host *Host
}

func (b *bridgeHandler) Tools() []endmin.MCPTool {
	desc := b.host.describe()
	exposed := endmin.ExposedToolNames()
	specs := make(map[string]endmin.MCPTool, len(desc.Tools)+len(WorkspaceToolNames)+len(PassthroughToolNames))
	knowledge := b.host.hasKnowledgeMap()
	for _, spec := range desc.Tools {
		if !slices.Contains(exposed, spec.Name) {
			continue
		}
		if spec.Name == endmin.ToolWorkflowKnowledgeSearch && !knowledge {
			continue
		}
		specs[spec.Name] = endmin.MCPTool{Name: spec.Name, Description: spec.Description, InputSchema: spec.Parameters}
	}
	if set, ok := b.host.cwdWorkspace(); ok {
		for _, tool := range set.tools {
			specs[tool.Name] = endmin.MCPTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Parameters}
		}
	}
	for name, tool := range b.host.passthrough {
		specs[name] = endmin.MCPTool{Name: name, Description: tool.Description, InputSchema: tool.Parameters}
	}
	names := BridgeToolNames()
	tools := make([]endmin.MCPTool, 0, len(names))
	for _, name := range names {
		if spec, ok := specs[name]; ok {
			tools = append(tools, spec)
		}
	}
	return tools
}

func (b *bridgeHandler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (endmin.MCPResult, error) {
	if workspaceCallable(name) {
		return b.callWorkspace(ctx, name, args)
	}
	if slices.Contains(PassthroughToolNames, name) {
		return b.callPassthrough(ctx, name, args)
	}
	if !slices.Contains(endmin.ExposedToolNames(), name) {
		return endmin.MCPResult{}, fmt.Errorf("%w: %s", ErrUnknownTool, name)
	}
	if !b.host.toolActive(name) {
		return endmin.MCPResult{IsError: true, Text: b.host.inactiveTool(name)}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return endmin.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	block, rewritten := b.host.engine.OnToolCall(ctx, endmin.ToolCallEvent{ToolName: name, Input: input})
	if block != nil && block.Block {
		return endmin.MCPResult{IsError: true, Text: block.Reason}, nil
	}
	params := args
	if rewritten != nil {
		encoded, err := json.Marshal(rewritten)
		if err != nil {
			return endmin.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
		}
		params = encoded
	}
	if progress == nil {
		progress = func(string) {}
	}
	result, err := b.host.engine.Execute(ctx, name, b.host.NewID(), params, progress)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return endmin.MCPResult{}, ctxErr
		}
		return endmin.MCPResult{IsError: true, Text: err.Error()}, nil
	}
	if result.Terminate {
		b.host.queue.setTerminate()
		b.host.spawn(b.host.cancelTurn)
	}
	return endmin.MCPResult{Text: result.Text, IsError: result.IsError}, nil
}

func RunBridge(ctx context.Context, socketPath, token string, stdin io.Reader, stdout io.Writer) (err error) {
	if ctx == nil {
		return ErrNilContext
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return err
	}
	defer errs.Join(&err, func() error {
		return errs.IgnoreClosed(conn.Close())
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
		if closeErr := errs.IgnoreClosed(conn.Close()); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
		wg.Wait()
	}
	select {
	case copyErr := <-copyErrCh:
		err = errors.Join(err, errs.IgnoreClosed(copyErr))
	default:
	}
	return err
}
