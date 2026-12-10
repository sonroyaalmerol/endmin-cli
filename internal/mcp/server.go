package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
)

const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	CodeCancelled      = -32800

	LatestProtocolVersion    = "2025-11-25"
	MethodInitialize         = "initialize"
	MethodPing               = "ping"
	MethodToolsList          = "tools/list"
	MethodToolsCall          = "tools/call"
	MethodRootsList          = "roots/list"
	NotificationProgress     = "notifications/progress"
	NotificationCancelled    = "notifications/cancelled"
	NotificationRootsChanged = "notifications/roots/list_changed"

	CancelledMessage = "request cancelled"

	serverIDPrefix = "srv-"
	maxLineBytes   = 16 << 20
)

var ProtocolVersions = []string{LatestProtocolVersion, "2025-06-18", "2025-03-26", "2024-11-05"}

var (
	ErrNoClient         = errors.New("mcp: no mcp client is attached to this context")
	ErrRootsUnsupported = errors.New("mcp: client does not support roots")
	ErrNilContext       = errors.New("mcp: nil context")
)

type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *Error) Error() string {
	return e.Message
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type Result struct {
	Text    string
	IsError bool
}

type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type Handler interface {
	Tools() []Tool
	Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (Result, error)
}

type RootsChangedHandler interface {
	RootsChanged()
}

type Client struct {
	s *server
}

type clientKey struct{}

type clientCapabilities struct {
	Roots *rootsCapability `json:"roots"`
}

type rootsCapability struct {
	ListChanged bool `json:"listChanged"`
}

func ClientFromContext(ctx context.Context) *Client {
	if ctx == nil {
		return nil
	}
	client, _ := ctx.Value(clientKey{}).(*Client)
	return client
}

func (c *Client) Roots(ctx context.Context) ([]string, error) {
	if c == nil || c.s == nil {
		return nil, ErrNoClient
	}
	return c.s.roots(ctx)
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type initializeParams struct {
	ProtocolVersion string          `json:"protocolVersion"`
	Capabilities    json.RawMessage `json:"capabilities"`
}

type serverCapabilities struct {
	Tools struct{} `json:"tools"`
}

type initializeResult struct {
	ProtocolVersion string             `json:"protocolVersion"`
	Capabilities    serverCapabilities `json:"capabilities"`
	ServerInfo      ServerInfo         `json:"serverInfo"`
}

type toolsListResult struct {
	Tools []Tool `json:"tools"`
}

type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Meta      struct {
		ProgressToken json.RawMessage `json:"progressToken"`
	} `json:"_meta"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callResult struct {
	Content []contentBlock `json:"content"`
	IsError bool           `json:"isError,omitempty"`
}

type progressParams struct {
	ProgressToken json.RawMessage `json:"progressToken"`
	Progress      int             `json:"progress"`
	Message       string          `json:"message"`
}

type rootsListResult struct {
	Roots []struct {
		URI  string `json:"uri"`
		Name string `json:"name,omitempty"`
	} `json:"roots"`
}

type progressCounter struct {
	mu    sync.Mutex
	s     *server
	token json.RawMessage
	n     int
}

type pendingCall struct {
	id        json.RawMessage
	name      string
	args      json.RawMessage
	token     json.RawMessage
	ctx       context.Context
	cancel    context.CancelFunc
	cancelled atomic.Bool
}

type server struct {
	ctx     context.Context
	w       io.Writer
	writeMu sync.Mutex
	handler Handler
	info    ServerInfo

	queueMu sync.Mutex
	queue   []*pendingCall
	running bool
	stopped bool
	calls   map[string]*pendingCall
	wg      sync.WaitGroup

	mu      sync.Mutex
	caps    clientCapabilities
	pending map[string]chan *message
	nextID  atomic.Int64
	abort   context.CancelCauseFunc
}

func Serve(ctx context.Context, r io.Reader, w io.Writer, h Handler, info ServerInfo) error {
	if ctx == nil {
		return ErrNilContext
	}
	serveCtx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	s := &server{w: w, handler: h, info: info, abort: abort, calls: map[string]*pendingCall{}, pending: map[string]chan *message{}}
	s.ctx = context.WithValue(serveCtx, clientKey{}, &Client{s: s})
	finished := make(chan error, 1)
	go func() { finished <- s.read(r) }()
	var err error
	select {
	case err = <-finished:
		if errors.Is(err, io.EOF) {
			err = nil
		}
	case <-serveCtx.Done():
		err = context.Cause(serveCtx)
	}
	if cause := context.Cause(serveCtx); cause != nil && !errors.Is(cause, context.Canceled) {
		err = cause
	}
	s.queueMu.Lock()
	s.stopped = true
	s.queueMu.Unlock()
	s.wg.Wait()
	return err
}

func (s *server) read(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	for scanner.Scan() {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		s.line(scanner.Bytes())
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return fmt.Errorf("mcp: line exceeds %d bytes", maxLineBytes)
		}
		return err
	}
	return io.EOF
}

func (s *server) line(raw []byte) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return
	}
	var msg message
	if err := json.Unmarshal(raw, &msg); err != nil {
		s.send(response{JSONRPC: "2.0", ID: json.RawMessage(`null`), Error: &Error{Code: CodeParseError, Message: "parse error: " + err.Error()}})
		return
	}
	if isNull(msg.ID) {
		s.notification(&msg)
		return
	}
	if msg.Method == "" && isResponse(raw, &msg) {
		s.respond(&msg)
		return
	}
	s.invoke(&msg)
}

func isResponse(raw []byte, msg *message) bool {
	if msg.Error != nil {
		return true
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return false
	}
	_, present := keys["result"]
	return present
}

func (s *server) notification(msg *message) {
	switch msg.Method {
	case NotificationCancelled:
		s.cancel(msg.Params)
	case NotificationRootsChanged:
		if h, ok := s.handler.(RootsChangedHandler); ok {
			h.RootsChanged()
		}
	}
}

func (s *server) cancel(params json.RawMessage) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if err := json.Unmarshal(params, &p); err != nil || isNull(p.RequestID) {
		return
	}
	s.queueMu.Lock()
	call := s.calls[idKey(p.RequestID)]
	s.queueMu.Unlock()
	if call == nil {
		return
	}
	call.cancelled.Store(true)
	call.cancel()
}

func (s *server) respond(msg *message) {
	s.mu.Lock()
	key := idKey(msg.ID)
	ch := s.pending[key]
	delete(s.pending, key)
	s.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- msg:
	default:
	}
}

func (s *server) roots(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	supported := s.caps.Roots != nil
	s.mu.Unlock()
	if !supported {
		return nil, ErrRootsUnsupported
	}
	raw, err := s.request(ctx, MethodRootsList, nil)
	if err != nil {
		return nil, err
	}
	var result rootsListResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("mcp: %s: %w", MethodRootsList, err)
	}
	paths := make([]string, 0, len(result.Roots))
	for _, root := range result.Roots {
		u, err := url.Parse(root.URI)
		if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") {
			return nil, fmt.Errorf("mcp: %s: %q is not a local file URI", MethodRootsList, root.URI)
		}
		paths = append(paths, filepath.FromSlash(u.Path))
	}
	return paths, nil
}

func (s *server) request(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	id := json.RawMessage(fmt.Sprintf("%q", serverIDPrefix+strconv.FormatInt(s.nextID.Add(1), 10)))
	key := idKey(id)
	ch := make(chan *message, 1)
	s.mu.Lock()
	s.pending[key] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, key)
		s.mu.Unlock()
	}()
	if err := s.write(message{JSONRPC: "2.0", ID: id, Method: method, Params: params}); err != nil {
		return nil, err
	}
	select {
	case msg := <-ch:
		if msg.Error != nil {
			return nil, msg.Error
		}
		if isNull(msg.Result) {
			return nil, fmt.Errorf("mcp: %s: response carries no result", method)
		}
		return msg.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *server) invoke(msg *message) {
	var result json.RawMessage
	var err *Error
	switch msg.Method {
	case MethodInitialize:
		result, err = s.initialize(msg.Params)
	case MethodPing:
		result = json.RawMessage(`{}`)
	case MethodToolsList:
		result, err = s.toolsList()
	case MethodToolsCall:
		call, cerr := newCall(msg.ID, msg.Params)
		if cerr != nil {
			s.send(s.errorReply(msg.ID, cerr))
			return
		}
		s.enqueue(call)
		return
	case "":
		err = &Error{Code: CodeInvalidRequest, Message: "invalid request: missing method"}
	default:
		err = &Error{Code: CodeMethodNotFound, Message: "unknown method " + msg.Method}
	}
	if err != nil {
		s.send(s.errorReply(msg.ID, err))
		return
	}
	s.send(response{JSONRPC: "2.0", ID: msg.ID, Result: result})
}

func (s *server) initialize(params json.RawMessage) (json.RawMessage, *Error) {
	var p initializeParams
	if len(bytes.TrimSpace(params)) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &Error{Code: CodeInvalidParams, Message: "invalid params: " + err.Error()}
		}
	}
	var caps clientCapabilities
	if len(bytes.TrimSpace(p.Capabilities)) > 0 {
		if err := json.Unmarshal(p.Capabilities, &caps); err != nil {
			caps = clientCapabilities{}
		}
	}
	s.mu.Lock()
	s.caps = caps
	s.mu.Unlock()
	version := LatestProtocolVersion
	if slices.Contains(ProtocolVersions, p.ProtocolVersion) {
		version = p.ProtocolVersion
	}
	return marshal(initializeResult{ProtocolVersion: version, Capabilities: serverCapabilities{}, ServerInfo: s.info})
}

func (s *server) toolsList() (json.RawMessage, *Error) {
	src := s.handler.Tools()
	tools := make([]Tool, 0, len(src))
	for _, tool := range src {
		if len(bytes.TrimSpace(tool.InputSchema)) == 0 {
			tool.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		tools = append(tools, tool)
	}
	return marshal(toolsListResult{Tools: tools})
}

func newCall(id, params json.RawMessage) (*pendingCall, *Error) {
	var p callParams
	if len(bytes.TrimSpace(params)) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &Error{Code: CodeInvalidParams, Message: "invalid params: " + err.Error()}
		}
	}
	if p.Name == "" {
		return nil, &Error{Code: CodeInvalidParams, Message: "invalid params: missing tool name"}
	}
	args := p.Arguments
	if isNull(args) {
		args = json.RawMessage(`{}`)
	}
	if args[0] != '{' {
		return nil, &Error{Code: CodeInvalidParams, Message: "invalid params: arguments must be an object"}
	}
	return &pendingCall{id: id, name: p.Name, args: args, token: bytes.TrimSpace(p.Meta.ProgressToken)}, nil
}

func (s *server) enqueue(call *pendingCall) {
	call.ctx, call.cancel = context.WithCancel(s.ctx)
	key := idKey(call.id)
	s.queueMu.Lock()
	if s.stopped {
		s.queueMu.Unlock()
		call.cancel()
		return
	}
	s.calls[key] = call
	s.queue = append(s.queue, call)
	if !s.running {
		s.running = true
		s.wg.Add(1)
		go s.drain()
	}
	s.queueMu.Unlock()
}

func (s *server) drain() {
	defer s.wg.Done()
	for {
		s.queueMu.Lock()
		if len(s.queue) == 0 {
			s.running = false
			s.queueMu.Unlock()
			return
		}
		call := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		if len(s.queue) == 0 {
			s.queue = nil
		}
		s.queueMu.Unlock()
		s.finish(call, s.runCall(call))
	}
}

func (s *server) runCall(call *pendingCall) *response {
	if call.cancelled.Load() {
		return s.cancelledReply(call.id)
	}
	progress := func(string) {}
	if !isNull(call.token) {
		counter := &progressCounter{s: s, token: call.token}
		progress = counter.send
	}
	res, err := s.handler.Call(call.ctx, call.name, call.args, progress)
	if err != nil {
		if call.cancelled.Load() {
			return s.cancelledReply(call.id)
		}
		result, mcpErr := marshal(callResult{Content: []contentBlock{{Type: "text", Text: err.Error()}}, IsError: true})
		if mcpErr != nil {
			reply := s.errorReply(call.id, mcpErr)
			return &reply
		}
		return &response{JSONRPC: "2.0", ID: call.id, Result: result}
	}
	result, mcpErr := marshal(callResult{Content: []contentBlock{{Type: "text", Text: res.Text}}, IsError: res.IsError})
	if mcpErr != nil {
		reply := s.errorReply(call.id, mcpErr)
		return &reply
	}
	return &response{JSONRPC: "2.0", ID: call.id, Result: result}
}

func (s *server) finish(call *pendingCall, reply *response) {
	s.send(reply)
	s.queueMu.Lock()
	delete(s.calls, idKey(call.id))
	s.queueMu.Unlock()
	call.cancel()
}

func (s *server) errorReply(id json.RawMessage, err *Error) response {
	return response{JSONRPC: "2.0", ID: id, Error: err}
}

func (s *server) cancelledReply(id json.RawMessage) *response {
	return &response{JSONRPC: "2.0", ID: id, Error: &Error{Code: CodeCancelled, Message: CancelledMessage}}
}

func idKey(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return string(trimmed)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return string(trimmed)
	}
	return string(canonical)
}

func (c *progressCounter) send(message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	c.s.send(notification{JSONRPC: "2.0", Method: NotificationProgress, Params: progressParams{ProgressToken: c.token, Progress: c.n, Message: message}})
}

func isNull(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

func marshal(value any) (json.RawMessage, *Error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, &Error{Code: CodeInternalError, Message: err.Error()}
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}

func (s *server) send(value any) {
	if err := s.write(value); err != nil && s.abort != nil {
		s.abort(err)
	}
}

func (s *server) write(value any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	encoder := json.NewEncoder(s.w)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		if s.abort != nil {
			s.abort(err)
		}
		return err
	}
	return nil
}
