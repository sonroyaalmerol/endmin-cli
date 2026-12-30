package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	methodToolsCall = "tools/call"

	cancelledMessage = "request cancelled"
)

// Serve offers the tools of h until r ends, and then answers what was asked.
func Serve(ctx context.Context, r io.Reader, w io.Writer, h Handler, info ServerInfo) error {
	if ctx == nil {
		return ErrNilContext
	}
	s := &service{stream: newStream(r, w), ctx: ctx, handler: h, turns: newTurns()}
	s.garbled = s.refuse
	server := sdk.NewServer(&sdk.Implementation{Name: info.Name, Version: info.Version}, &sdk.ServerOptions{
		Capabilities:              &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}},
		SupportedProtocolVersions: protocolVersions,
	})
	server.AddReceivingMiddleware(s.receive)
	session, err := server.Connect(ctx, opened{s}, nil)
	if err != nil {
		return err
	}
	s.start(r)
	ended := make(chan error, 1)
	go func() { ended <- session.Wait() }()
	select {
	case err = <-ended:
		return err
	case <-ctx.Done():
		return errors.Join(context.Cause(ctx), session.Close())
	}
}

// service answers from the handler itself, so that the tools offered are the
// ones it has at that moment.
type service struct {
	*stream
	ctx     context.Context
	handler Handler
	turns   *turns
}

func (s *service) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := s.stream.Read(ctx)
	if errors.Is(err, io.EOF) {
		// The SDK cancels what still runs once its reader ends.
		select {
		case <-s.turns.end():
		case <-s.closed:
		}
		return nil, err
	}
	if req, ok := msg.(*jsonrpc.Request); ok && req.IsCall() {
		s.turns.expect(req.ID, req.Method == methodToolsCall)
	}
	return msg, err
}

func (s *service) Write(ctx context.Context, msg jsonrpc.Message) error {
	if resp, ok := msg.(*jsonrpc.Response); ok {
		defer s.turns.answered(resp.ID)
	}
	if s.ctx.Err() != nil {
		// The peer may have stopped reading, which would hold up the end.
		return context.Cause(s.ctx)
	}
	return s.stream.Write(ctx, msg)
}

func (s *service) refuse(cause error) {
	reply, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      *int   `json:"id"`
		Error   Error  `json:"error"`
	}{JSONRPC: "2.0", Error: Error{Code: CodeParseError, Message: "parse error: " + cause.Error()}})
	if err == nil {
		err = s.writeLine(s.ctx, reply)
	}
	if err != nil {
		slog.Debug("mcp: refuse a line", "error", err)
	}
}

func (s *service) receive(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		switch req := req.(type) {
		case *sdk.ListToolsRequest:
			return s.list(), nil
		case *sdk.CallToolRequest:
			result, err := s.call(ctx, req)
			if err != nil {
				return nil, err
			}
			return result, nil
		}
		return next(ctx, method, req)
	}
}

func (s *service) list() *sdk.ListToolsResult {
	src := s.handler.Tools()
	tools := make([]*sdk.Tool, 0, len(src))
	for _, tool := range src {
		out := &sdk.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema}
		if isNull(tool.InputSchema) {
			out.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		if ReadsOnly(s.handler, tool.Name) {
			out.Annotations = &sdk.ToolAnnotations{ReadOnlyHint: true}
		}
		if tool.Meta.AlwaysLoad {
			out.Meta = sdk.Meta{alwaysLoadKey: true}
		}
		tools = append(tools, out)
	}
	return &sdk.ListToolsResult{Tools: tools}
}

func (s *service) call(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	name, args := req.Params.Name, req.Params.Arguments
	if name == "" {
		return nil, &Error{Code: CodeInvalidParams, Message: "invalid params: missing tool name"}
	}
	if isNull(args) {
		args = json.RawMessage(`{}`)
	}
	if args[0] != '{' {
		return nil, &Error{Code: CodeInvalidParams, Message: "invalid params: arguments must be an object"}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(s.ctx, func() { cancel(context.Cause(s.ctx)) })()
	if err := s.turns.wait(ctx, req.GetID(), RunsParallel(s.handler, name)); err != nil {
		return nil, &Error{Code: CodeCancelled, Message: cancelledMessage}
	}
	res, err := s.handler.Call(ctx, name, args, progressTo(ctx, req))
	if err != nil {
		if ctx.Err() != nil {
			return nil, &Error{Code: CodeCancelled, Message: cancelledMessage}
		}
		res = Result{Text: err.Error(), IsError: true}
	}
	content := []sdk.Content{&sdk.TextContent{Text: res.Text}}
	for _, img := range res.Images {
		content = append(content, &sdk.ImageContent{Data: img.Data, MIMEType: img.MediaType})
	}
	return &sdk.CallToolResult{Content: content, IsError: res.IsError}, nil
}

func progressTo(ctx context.Context, req *sdk.CallToolRequest) func(string) {
	token := req.Params.GetProgressToken()
	if token == nil {
		return func(string) {}
	}
	var mu sync.Mutex
	n := 0
	return func(message string) {
		mu.Lock()
		defer mu.Unlock()
		n++
		note := &sdk.ProgressNotificationParams{ProgressToken: token, Progress: float64(n), Message: message}
		if err := req.Session.NotifyProgress(ctx, note); err != nil {
			slog.Debug("mcp: report progress", "error", err)
		}
	}
}
