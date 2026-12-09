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
	"strings"
	"sync"

	"github.com/sonroyaalmerol/snry-ai-logic/mwp"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/internal/idgen"
)

const bridgeDirPattern = "snry-agy-bridge-"

type bridge struct {
	host  *Host
	dir   string
	path  string
	token string
	ln    net.Listener
	once  sync.Once
}

func newBridge(ctx context.Context, host *Host) (*bridge, error) {
	dir, err := os.MkdirTemp("", bridgeDirPattern)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	token, err := idgen.RandomHex(16)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	path := filepath.Join(dir, "bridge.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	b := &bridge{host: host, dir: dir, path: path, token: token, ln: ln}
	go b.serve(ctx)
	return b, nil
}

func (b *bridge) serve(ctx context.Context) {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			return
		}
		go b.handle(ctx, conn)
	}
}

func (b *bridge) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReaderSize(conn, 64*1024)
	line, err := reader.ReadString('\n')
	if err != nil {
		return
	}
	if strings.TrimSpace(line) != b.token {
		b.host.emit(EventBridgeReject, "", map[string]any{"reason": ErrBridgeToken.Error()})
		return
	}
	handler := &bridgeHandler{host: b.host}
	if err := mwp.MCPServe(ctx, reader, conn, handler, mwp.MCPServerInfo{Name: "snry-agy", Version: "1"}); err != nil && !errors.Is(err, io.EOF) {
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

func (b *bridge) close() {
	b.once.Do(func() {
		if b.ln != nil {
			_ = b.ln.Close()
		}
		_ = os.RemoveAll(b.dir)
	})
}

type bridgeHandler struct {
	host *Host
}

func (b *bridgeHandler) Tools() []mwp.MCPTool {
	desc := b.host.describe()
	exposed := mwp.ExposedToolNames()
	tools := make([]mwp.MCPTool, 0, len(desc.Tools))
	for _, spec := range desc.Tools {
		if !contains(exposed, spec.Name) || !b.host.toolActive(spec.Name) {
			continue
		}
		tools = append(tools, mwp.MCPTool{Name: spec.Name, Description: spec.Description, InputSchema: spec.Parameters})
	}
	return tools
}

func (b *bridgeHandler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mwp.MCPResult, error) {
	if !contains(mwp.ExposedToolNames(), name) {
		return mwp.MCPResult{}, fmt.Errorf("%w: %s", ErrUnknownTool, name)
	}
	if !b.host.toolActive(name) {
		return mwp.MCPResult{IsError: true, Text: fmt.Sprintf("%s: %s", ErrInactiveTool.Error(), name)}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return mwp.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	block, rewritten := b.host.engine.OnToolCall(ctx, mwp.ToolCallEvent{ToolName: name, Input: input})
	if block != nil && block.Block {
		return mwp.MCPResult{IsError: true, Text: block.Reason}, nil
	}
	params := args
	if rewritten != nil {
		encoded, err := json.Marshal(rewritten)
		if err != nil {
			return mwp.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
		}
		params = encoded
	}
	if progress == nil {
		progress = func(string) {}
	}
	result, err := b.host.engine.Execute(ctx, name, b.host.NewID(), params, progress)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mwp.MCPResult{}, ctxErr
		}
		return mwp.MCPResult{IsError: true, Text: err.Error()}, nil
	}
	if result.Terminate {
		b.host.setTerminate()
		go b.host.cancelTurn()
	}
	return mwp.MCPResult{Text: result.Text, IsError: result.IsError}, nil
}

func RunBridge(ctx context.Context, socketPath, token string, stdin io.Reader, stdout io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "%s\n", token); err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(conn, stdin)
		if closer, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		}
	}()
	done := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(stdout, conn)
		done <- copyErr
	}()
	select {
	case copyErr := <-done:
		return copyErr
	case <-ctx.Done():
		_ = conn.Close()
		<-done
		return ctx.Err()
	}
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
