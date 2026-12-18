package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
)

const (
	MCPCodeParseError     = -32700
	MCPCodeInvalidRequest = -32600
	MCPCodeMethodNotFound = -32601
	MCPCodeInvalidParams  = -32602
	MCPCodeInternalError  = -32603
	MCPCodeCancelled      = -32800

	MCPLatestProtocolVersion = "2025-11-25"
	MCPMethodInitialize      = "initialize"
	MCPMethodPing            = "ping"
	MCPMethodToolsList       = "tools/list"
	MCPMethodToolsCall       = "tools/call"
	MCPMethodRootsList       = "roots/list"
	MCPNotificationProgress  = "notifications/progress"
	MCPNotificationCancelled = "notifications/cancelled"

	MCPCancelledMessage = "request cancelled"

	maxLineBytes = 16 << 20
)

var MCPProtocolVersions = []string{MCPLatestProtocolVersion, "2025-06-18", "2025-03-26", "2024-11-05"}

var ErrMCPNilContext = errors.New("mcp: nil context")

type MCPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *MCPError) Error() string {
	return e.Message
}

type MCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations MCPAnnotations  `json:"annotations,omitzero"`
	Meta        MCPToolMeta     `json:"_meta,omitzero"`
}

type MCPAnnotations struct {
	ReadOnly bool `json:"readOnlyHint,omitempty"`
}

// MCPToolMeta carries client hints. agy serves client MCP tools only through
// call_mcp_tool unless a tool asks to be loaded as a function of its own.
type MCPToolMeta struct {
	AlwaysLoad bool `json:"antigravity/alwaysLoad,omitempty"`
}

type MCPResult struct {
	Text    string
	IsError bool
	// Images follow the text, for a client that shows its model images.
	Images []Image
}

type MCPServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type MCPHandler interface {
	Tools() []MCPTool
	Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (MCPResult, error)
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *MCPError       `json:"error,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *MCPError       `json:"error,omitempty"`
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
	ServerInfo      MCPServerInfo      `json:"serverInfo"`
}

type toolsListResult struct {
	Tools []MCPTool `json:"tools"`
}

type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Meta      struct {
		ProgressToken json.RawMessage `json:"progressToken"`
	} `json:"_meta"`
}

type contentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// resultContent is a result as MCP content: its text, then its images.
func resultContent(res MCPResult) []contentBlock {
	content := []contentBlock{{Type: "text", Text: res.Text}}
	for _, img := range res.Images {
		content = append(content, contentBlock{Type: "image", Data: img.Base64(), MimeType: img.MediaType})
	}
	return content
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
	parallel  bool
}

type server struct {
	ctx     context.Context
	w       io.Writer
	writeMu sync.Mutex
	handler MCPHandler
	info    MCPServerInfo

	queueMu sync.Mutex
	queue   []*pendingCall
	running int
	alone   bool // the running call may not overlap
	stopped bool
	calls   map[string]*pendingCall
	wg      sync.WaitGroup

	abort context.CancelCauseFunc
}

func MCPServe(ctx context.Context, r io.Reader, w io.Writer, h MCPHandler, info MCPServerInfo) error {
	if ctx == nil {
		return ErrMCPNilContext
	}
	serveCtx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	s := &server{w: w, handler: h, info: info, abort: abort, calls: map[string]*pendingCall{}}
	s.ctx = serveCtx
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
		s.send(response{JSONRPC: "2.0", ID: json.RawMessage(`null`), Error: &MCPError{Code: MCPCodeParseError, Message: "parse error: " + err.Error()}})
		return
	}
	if isNull(msg.ID) {
		s.notification(&msg)
		return
	}
	if msg.Method == "" && isResponse(raw, &msg) {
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
	if msg.Method == MCPNotificationCancelled {
		s.cancel(msg.Params)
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

func (s *server) invoke(msg *message) {
	var result json.RawMessage
	var err *MCPError
	switch msg.Method {
	case MCPMethodInitialize:
		result, err = s.initialize(msg.Params)
	case MCPMethodPing:
		result = json.RawMessage(`{}`)
	case MCPMethodToolsList:
		result, err = s.toolsList()
	case MCPMethodToolsCall:
		call, cerr := newCall(msg.ID, msg.Params)
		if cerr != nil {
			s.send(s.errorReply(msg.ID, cerr))
			return
		}
		s.enqueue(call)
		return
	case "":
		err = &MCPError{Code: MCPCodeInvalidRequest, Message: "invalid request: missing method"}
	default:
		err = &MCPError{Code: MCPCodeMethodNotFound, Message: "unknown method " + msg.Method}
	}
	if err != nil {
		s.send(s.errorReply(msg.ID, err))
		return
	}
	s.send(response{JSONRPC: "2.0", ID: msg.ID, Result: result})
}

func (s *server) initialize(params json.RawMessage) (json.RawMessage, *MCPError) {
	var p initializeParams
	if len(bytes.TrimSpace(params)) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &MCPError{Code: MCPCodeInvalidParams, Message: "invalid params: " + err.Error()}
		}
	}
	version := MCPLatestProtocolVersion
	if slices.Contains(MCPProtocolVersions, p.ProtocolVersion) {
		version = p.ProtocolVersion
	}
	return marshal(initializeResult{ProtocolVersion: version, Capabilities: serverCapabilities{}, ServerInfo: s.info})
}

func (s *server) toolsList() (json.RawMessage, *MCPError) {
	src := s.handler.Tools()
	tools := make([]MCPTool, 0, len(src))
	for _, tool := range src {
		if len(bytes.TrimSpace(tool.InputSchema)) == 0 {
			tool.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		tool.Annotations.ReadOnly = RunsParallel(s.handler, tool.Name)
		tools = append(tools, tool)
	}
	return marshal(toolsListResult{Tools: tools})
}

func newCall(id, params json.RawMessage) (*pendingCall, *MCPError) {
	var p callParams
	if len(bytes.TrimSpace(params)) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &MCPError{Code: MCPCodeInvalidParams, Message: "invalid params: " + err.Error()}
		}
	}
	if p.Name == "" {
		return nil, &MCPError{Code: MCPCodeInvalidParams, Message: "invalid params: missing tool name"}
	}
	args := p.Arguments
	if isNull(args) {
		args = json.RawMessage(`{}`)
	}
	if args[0] != '{' {
		return nil, &MCPError{Code: MCPCodeInvalidParams, Message: "invalid params: arguments must be an object"}
	}
	return &pendingCall{id: id, name: p.Name, args: args, token: bytes.TrimSpace(p.Meta.ProgressToken)}, nil
}

func (s *server) enqueue(call *pendingCall) {
	call.ctx, call.cancel = context.WithCancel(s.ctx)
	call.parallel = RunsParallel(s.handler, call.name)
	key := idKey(call.id)
	s.queueMu.Lock()
	if s.stopped {
		s.queueMu.Unlock()
		call.cancel()
		return
	}
	s.calls[key] = call
	s.queue = append(s.queue, call)
	s.startLocked()
	s.queueMu.Unlock()
}

// startLocked starts the queued calls whose turn it is, in order: a call that
// may not overlap waits for those before it and holds back those after it.
func (s *server) startLocked() {
	for len(s.queue) > 0 && !s.alone && s.running < maxParallelCalls {
		call := s.queue[0]
		if !call.parallel && s.running > 0 {
			return
		}
		s.queue[0] = nil
		s.queue = s.queue[1:]
		s.running++
		s.alone = !call.parallel
		s.wg.Add(1)
		go s.serve(call)
	}
}

func (s *server) serve(call *pendingCall) {
	defer s.wg.Done()
	s.finish(call, s.runCall(call))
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
		res = MCPResult{Text: err.Error(), IsError: true}
	}
	return &response{JSONRPC: "2.0", ID: call.id, Result: &callResult{Content: resultContent(res), IsError: res.IsError}}
}

func (s *server) finish(call *pendingCall, reply *response) {
	s.send(reply)
	s.queueMu.Lock()
	delete(s.calls, idKey(call.id))
	s.running--
	s.alone = false
	s.startLocked()
	s.queueMu.Unlock()
	call.cancel()
}

func (s *server) errorReply(id json.RawMessage, err *MCPError) response {
	return response{JSONRPC: "2.0", ID: id, Error: err}
}

func (s *server) cancelledReply(id json.RawMessage) *response {
	return &response{JSONRPC: "2.0", ID: id, Error: &MCPError{Code: MCPCodeCancelled, Message: MCPCancelledMessage}}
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
	c.s.send(notification{JSONRPC: "2.0", Method: MCPNotificationProgress, Params: progressParams{ProgressToken: c.token, Progress: c.n, Message: message}})
}

func isNull(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

func marshal(value any) (json.RawMessage, *MCPError) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, &MCPError{Code: MCPCodeInternalError, Message: err.Error()}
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

const (
	clientIDPrefix             = "cli-"
	MCPNotificationInitialized = "notifications/initialized"
)

var (
	ErrMCPConnClosed = errors.New("mcp: connection closed")
)

type MCPConn struct {
	ctx  context.Context
	r    io.Reader
	w    io.WriteCloser
	info MCPServerInfo

	rootsMu sync.Mutex
	roots   []string

	writeMu sync.Mutex
	done    chan struct{}
	once    sync.Once
	err     error

	mu      sync.Mutex
	pending map[string]chan *message
	nextID  atomic.Int64
	wg      sync.WaitGroup
}

func NewMCPConn(ctx context.Context, r io.Reader, w io.WriteCloser, info MCPServerInfo) *MCPConn {
	c := &MCPConn{
		ctx:     ctx,
		r:       r,
		w:       w,
		info:    info,
		done:    make(chan struct{}),
		pending: make(map[string]chan *message),
	}
	c.wg.Go(c.readLoop)
	return c
}

func (c *MCPConn) SetRoots(roots []string) {
	c.rootsMu.Lock()
	c.roots = append([]string(nil), roots...)
	c.rootsMu.Unlock()
}

func (c *MCPConn) Initialize(ctx context.Context) error {
	if ctx == nil {
		return ErrMCPNilContext
	}
	capabilities := json.RawMessage(`{}`)
	if len(c.rootsList()) > 0 {
		capabilities = json.RawMessage(`{"roots":{"listChanged":true}}`)
	}
	params := initializeParams{ProtocolVersion: MCPLatestProtocolVersion, Capabilities: capabilities}
	var result initializeResult
	if err := c.request(ctx, MCPMethodInitialize, params, &result); err != nil {
		return err
	}
	return c.notify(MCPNotificationInitialized, nil)
}

func (c *MCPConn) ListTools(ctx context.Context) ([]MCPTool, error) {
	var result toolsListResult
	if err := c.request(ctx, MCPMethodToolsList, nil, &result); err != nil {
		return nil, err
	}
	return result.Tools, nil
}

func (c *MCPConn) CallTool(ctx context.Context, name string, args json.RawMessage) (MCPResult, error) {
	if isNull(args) {
		args = json.RawMessage(`{}`)
	}
	params := callParams{Name: name, Arguments: args}
	var result callResult
	if err := c.request(ctx, MCPMethodToolsCall, params, &result); err != nil {
		return MCPResult{}, err
	}
	var text string
	var images []Image
	for _, block := range result.Content {
		switch block.Type {
		case "text":
			if text == "" {
				text = block.Text
			} else {
				text += "\n" + block.Text
			}
		case "image":
			if img, err := DecodeImage(block.MimeType, block.Data); err == nil {
				images = append(images, img)
			}
		}
	}
	return MCPResult{Text: text, IsError: result.IsError, Images: images}, nil
}

func (c *MCPConn) Close() error {
	c.shutdown()
	return c.err
}

func (c *MCPConn) rootsList() []string {
	c.rootsMu.Lock()
	defer c.rootsMu.Unlock()
	return append([]string(nil), c.roots...)
}

func (c *MCPConn) readLoop() {
	defer c.shutdown()
	scanner := bufio.NewScanner(c.r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	for scanner.Scan() {
		if c.ctx != nil && c.ctx.Err() != nil {
			return
		}
		c.line(scanner.Bytes())
	}
}

func (c *MCPConn) line(raw []byte) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return
	}
	var msg message
	if err := json.Unmarshal(raw, &msg); err != nil {
		return
	}
	if msg.Method != "" {
		if isNull(msg.ID) {
			return
		}
		c.wg.Go(func() {
			c.serveRequest(msg)
		})
		return
	}
	if isNull(msg.ID) {
		return
	}
	c.deliver(msg)
}

func (c *MCPConn) serveRequest(msg message) {
	var result any
	var rpcErr *MCPError
	switch msg.Method {
	case MCPMethodRootsList:
		result = c.rootsResult()
	case MCPMethodPing:
		result = struct{}{}
	default:
		rpcErr = &MCPError{Code: MCPCodeMethodNotFound, Message: "unknown method " + msg.Method}
	}
	reply := message{JSONRPC: "2.0", ID: msg.ID}
	if rpcErr != nil {
		reply.Error = rpcErr
	} else {
		data, err := json.Marshal(result)
		if err != nil {
			reply.Error = &MCPError{Code: MCPCodeInternalError, Message: err.Error()}
		} else {
			reply.Result = data
		}
	}
	if err := c.write(reply); err != nil {
		return
	}
}

func (c *MCPConn) rootsResult() rootsListResult {
	var result rootsListResult
	for _, root := range c.rootsList() {
		result.Roots = append(result.Roots, struct {
			URI  string `json:"uri"`
			Name string `json:"name,omitempty"`
		}{
			URI:  (&url.URL{Scheme: "file", Path: filepath.ToSlash(root)}).String(),
			Name: filepath.Base(root),
		})
	}
	return result
}

func (c *MCPConn) request(ctx context.Context, method string, params, result any) error {
	if ctx == nil {
		return ErrMCPNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := json.RawMessage(fmt.Sprintf("%q", clientIDPrefix+strconv.FormatInt(c.nextID.Add(1), 10)))
	key := idKey(id)
	ch := make(chan *message, 1)
	select {
	case <-c.done:
		return ErrMCPConnClosed
	default:
	}
	c.mu.Lock()
	c.pending[key] = ch
	c.mu.Unlock()
	msg := message{JSONRPC: "2.0", ID: id, Method: method}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			c.forget(key)
			return err
		}
		msg.Params = raw
	}
	if err := c.write(msg); err != nil {
		c.forget(key)
		return err
	}
	select {
	case reply := <-ch:
		if reply.Error != nil {
			return reply.Error
		}
		if result == nil {
			return nil
		}
		if len(reply.Result) == 0 || isNull(reply.Result) {
			return fmt.Errorf("mcp: %s: response carries no result", method)
		}
		if err := json.Unmarshal(reply.Result, result); err != nil {
			return fmt.Errorf("mcp: %s: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		c.forget(key)
		if err := c.notify(MCPNotificationCancelled, map[string]any{"requestId": id}); err != nil {
			return errors.Join(ctx.Err(), err)
		}
		return ctx.Err()
	case <-c.done:
		c.forget(key)
		return ErrMCPConnClosed
	}
}

func (c *MCPConn) notify(method string, params any) error {
	msg := message{JSONRPC: "2.0", Method: method}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		msg.Params = raw
	}
	return c.write(msg)
}

func (c *MCPConn) deliver(msg message) {
	key := idKey(msg.ID)
	c.mu.Lock()
	ch := c.pending[key]
	delete(c.pending, key)
	c.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- &msg:
	default:
	}
}

func (c *MCPConn) forget(key string) {
	c.mu.Lock()
	delete(c.pending, key)
	c.mu.Unlock()
}

func (c *MCPConn) write(value any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		return ErrMCPConnClosed
	default:
	}
	encoder := json.NewEncoder(c.w)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}

func (c *MCPConn) shutdown() {
	c.once.Do(func() {
		close(c.done)
		c.mu.Lock()
		pending := c.pending
		c.pending = make(map[string]chan *message)
		c.mu.Unlock()
		for _, ch := range pending {
			select {
			case ch <- &message{Error: &MCPError{Code: MCPCodeCancelled, Message: MCPCancelledMessage}}:
			default:
			}
		}
		var err error
		if c.w != nil {
			err = errors.Join(err, base.IgnoreClosed(c.w.Close()))
		}
		if closer, ok := c.r.(io.Closer); ok {
			err = errors.Join(err, base.IgnoreClosed(closer.Close()))
		}
		c.err = err
	})
}
