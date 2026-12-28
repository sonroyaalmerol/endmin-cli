// Package mcp is the MCP protocol: the server that offers tools to an agent
// process, the client connection that calls another server, and the tool
// types they exchange.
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
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	CodeCancelled      = -32800

	LatestProtocolVersion = "2025-11-25"
	MethodInitialize      = "initialize"
	MethodPing            = "ping"
	MethodToolsList       = "tools/list"
	MethodToolsCall       = "tools/call"
	MethodRootsList       = "roots/list"
	NotificationProgress  = "notifications/progress"
	NotificationCancelled = "notifications/cancelled"

	CancelledMessage = "request cancelled"

	maxLineBytes = 16 << 20
	// maxParallelCalls is how many calls that may overlap run at once.
	maxParallelCalls = 8
)

var ProtocolVersions = []string{LatestProtocolVersion, "2025-06-18", "2025-03-26", "2024-11-05"}

var ErrNilContext = errors.New("mcp: nil context")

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
	Annotations Annotations     `json:"annotations,omitzero"`
	Meta        ToolMeta        `json:"_meta,omitzero"`
}

type Annotations struct {
	ReadOnly bool `json:"readOnlyHint,omitempty"`
}

// ToolMeta carries client hints. agy serves client MCP tools only through
// call_mcp_tool unless a tool asks to be loaded as a function of its own.
type ToolMeta struct {
	AlwaysLoad bool `json:"antigravity/alwaysLoad,omitempty"`
}

type Result struct {
	Text    string
	IsError bool
	// Images follow the text, for a client that shows its model images.
	Images []llm.Image
}

type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type Handler interface {
	Tools() []Tool
	Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (Result, error)
}

type ParallelTools interface {
	Parallel(name string) bool
}

type ReadOnlyTools interface {
	ReadOnly(name string) bool
}

func RunsParallel(h Handler, name string) bool {
	tools, ok := h.(ParallelTools)
	return ok && tools.Parallel(name)
}

func ReadsOnly(h Handler, name string) bool {
	if tools, ok := h.(ReadOnlyTools); ok {
		return tools.ReadOnly(name)
	}
	return RunsParallel(h, name)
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
	Result  any             `json:"result,omitempty"`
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
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// resultContent is a result as MCP content: its text, then its images.
func resultContent(res Result) []contentBlock {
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
	handler Handler
	info    ServerInfo

	queueMu sync.Mutex
	queue   []*pendingCall
	running int
	alone   bool // the running call may not overlap
	stopped bool
	calls   map[string]*pendingCall
	wg      sync.WaitGroup

	abort context.CancelCauseFunc
}

func Serve(ctx context.Context, r io.Reader, w io.Writer, h Handler, info ServerInfo) error {
	if ctx == nil {
		return ErrNilContext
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
		s.send(response{JSONRPC: "2.0", ID: json.RawMessage(`null`), Error: &Error{Code: CodeParseError, Message: "parse error: " + err.Error()}})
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
	if msg.Method == NotificationCancelled {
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
	var result any
	var err *Error
	switch msg.Method {
	case MethodInitialize:
		result, err = s.initialize(msg.Params)
	case MethodPing:
		result = struct{}{}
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

func (s *server) initialize(params json.RawMessage) (initializeResult, *Error) {
	var p initializeParams
	if len(bytes.TrimSpace(params)) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return initializeResult{}, &Error{Code: CodeInvalidParams, Message: "invalid params: " + err.Error()}
		}
	}
	version := LatestProtocolVersion
	if slices.Contains(ProtocolVersions, p.ProtocolVersion) {
		version = p.ProtocolVersion
	}
	return initializeResult{ProtocolVersion: version, Capabilities: serverCapabilities{}, ServerInfo: s.info}, nil
}

func (s *server) toolsList() (toolsListResult, *Error) {
	src := s.handler.Tools()
	tools := make([]Tool, 0, len(src))
	for _, tool := range src {
		if len(bytes.TrimSpace(tool.InputSchema)) == 0 {
			tool.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		tool.Annotations.ReadOnly = ReadsOnly(s.handler, tool.Name)
		tools = append(tools, tool)
	}
	return toolsListResult{Tools: tools}, nil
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
	for len(s.queue) > 0 && !s.alone && s.running < maxParallelCalls && s.ctx.Err() == nil {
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
		if s.ctx.Err() != nil && (errors.Is(err, s.ctx.Err()) || errors.Is(err, context.Cause(s.ctx))) {
			return nil
		}
		res = Result{Text: err.Error(), IsError: true}
	}
	return &response{JSONRPC: "2.0", ID: call.id, Result: &callResult{Content: resultContent(res), IsError: res.IsError}}
}

func (s *server) finish(call *pendingCall, reply *response) {
	if reply != nil {
		s.send(reply)
	}
	s.queueMu.Lock()
	delete(s.calls, idKey(call.id))
	s.running--
	s.alone = false
	s.startLocked()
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
	if len(trimmed) == 0 {
		return ""
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return string(trimmed)
		}
		return "s:" + text
	case 't':
		if bytes.Equal(trimmed, []byte("true")) {
			return "b:true"
		}
	case 'f':
		if bytes.Equal(trimmed, []byte("false")) {
			return "b:false"
		}
	case 'n':
		if isNull(trimmed) {
			return "z"
		}
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if json.Valid(trimmed) {
			return "n:" + string(trimmed)
		}
		return string(trimmed)
	}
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
	return "j:" + string(canonical)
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

func (s *server) send(value any) {
	if err := s.write(value); err != nil && s.abort != nil {
		s.abort(err)
	}
}

func (s *server) write(value any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	buf := base.Buffers.Get()
	defer base.Buffers.Put(buf)
	encoder := json.NewEncoder(buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		if s.abort != nil {
			s.abort(err)
		}
		return err
	}
	written, err := s.w.Write(buf.Bytes())
	if err == nil && written < buf.Len() {
		err = io.ErrShortWrite
	}
	if err != nil {
		if s.abort != nil {
			s.abort(err)
		}
		return err
	}
	return nil
}

const (
	clientIDPrefix          = "cli-"
	NotificationInitialized = "notifications/initialized"
)

var (
	ErrConnClosed = errors.New("mcp: connection closed")
	// ErrUnsent means no part of the request reached the transport.
	ErrUnsent = errors.New("mcp: request not sent")
)

type Conn struct {
	ctx  context.Context
	r    io.Reader
	w    io.WriteCloser
	info ServerInfo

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

func NewConn(ctx context.Context, r io.Reader, w io.WriteCloser, info ServerInfo) *Conn {
	c := &Conn{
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

func (c *Conn) SetRoots(roots []string) {
	c.rootsMu.Lock()
	c.roots = append([]string(nil), roots...)
	c.rootsMu.Unlock()
}

func (c *Conn) Initialize(ctx context.Context) error {
	if ctx == nil {
		return ErrNilContext
	}
	capabilities := json.RawMessage(`{}`)
	if len(c.rootsList()) > 0 {
		capabilities = json.RawMessage(`{"roots":{"listChanged":true}}`)
	}
	params := initializeParams{ProtocolVersion: LatestProtocolVersion, Capabilities: capabilities}
	var result initializeResult
	if err := c.request(ctx, MethodInitialize, params, &result); err != nil {
		return err
	}
	return c.notify(NotificationInitialized, nil)
}

func (c *Conn) ListTools(ctx context.Context) ([]Tool, error) {
	var result toolsListResult
	if err := c.request(ctx, MethodToolsList, nil, &result); err != nil {
		return nil, err
	}
	return result.Tools, nil
}

func (c *Conn) CallTool(ctx context.Context, name string, args json.RawMessage) (Result, error) {
	if isNull(args) {
		args = json.RawMessage(`{}`)
	}
	params := callParams{Name: name, Arguments: args}
	var result callResult
	if err := c.request(ctx, MethodToolsCall, params, &result); err != nil {
		return Result{}, err
	}
	// Join returns a single block unchanged and sizes longer results once.
	parts := make([]string, 0, 8)
	var images []llm.Image
	for _, block := range result.Content {
		switch block.Type {
		case "text":
			// Only empty blocks after the first nonempty one add a newline.
			if block.Text != "" || len(parts) > 0 {
				parts = append(parts, block.Text)
			}
		case "image":
			if img, err := llm.DecodeImage(block.MimeType, block.Data); err == nil {
				images = append(images, img)
			}
		}
	}
	return Result{Text: strings.Join(parts, "\n"), IsError: result.IsError, Images: images}, nil
}

func (c *Conn) Close() error {
	c.shutdown()
	return c.err
}

// Done is closed once the connection is: the server went away or Close ran.
func (c *Conn) Done() <-chan struct{} { return c.done }

func (c *Conn) rootsList() []string {
	c.rootsMu.Lock()
	defer c.rootsMu.Unlock()
	return append([]string(nil), c.roots...)
}

func (c *Conn) readLoop() {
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

func (c *Conn) line(raw []byte) {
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

func (c *Conn) serveRequest(msg message) {
	var result any
	var rpcErr *Error
	switch msg.Method {
	case MethodRootsList:
		result = c.rootsResult()
	case MethodPing:
		result = struct{}{}
	default:
		rpcErr = &Error{Code: CodeMethodNotFound, Message: "unknown method " + msg.Method}
	}
	reply := message{JSONRPC: "2.0", ID: msg.ID}
	if rpcErr != nil {
		reply.Error = rpcErr
	} else {
		data, err := json.Marshal(result)
		if err != nil {
			reply.Error = &Error{Code: CodeInternalError, Message: err.Error()}
		} else {
			reply.Result = data
		}
	}
	if err := c.write(reply); err != nil {
		return
	}
}

func (c *Conn) rootsResult() rootsListResult {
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

func (c *Conn) request(ctx context.Context, method string, params, result any) error {
	if ctx == nil {
		return ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := json.RawMessage(fmt.Sprintf("%q", clientIDPrefix+strconv.FormatInt(c.nextID.Add(1), 10)))
	key := idKey(id)
	ch := make(chan *message, 1)
	select {
	case <-c.done:
		return errors.Join(ErrUnsent, ErrConnClosed)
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
		if err := c.notify(NotificationCancelled, map[string]any{"requestId": id}); err != nil {
			return errors.Join(ctx.Err(), err)
		}
		return ctx.Err()
	case <-c.done:
		c.forget(key)
		return ErrConnClosed
	}
}

func (c *Conn) notify(method string, params any) error {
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

func (c *Conn) deliver(msg message) {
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

func (c *Conn) forget(key string) {
	c.mu.Lock()
	delete(c.pending, key)
	c.mu.Unlock()
}

type frameWriter struct {
	io.Writer
	written int
}

func (w *frameWriter) Write(data []byte) (int, error) {
	n, err := w.Writer.Write(data)
	w.written += n
	if n != len(data) && err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}

func (c *Conn) write(value any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		return errors.Join(ErrUnsent, ErrConnClosed)
	default:
	}
	frame := &frameWriter{Writer: c.w}
	encoder := json.NewEncoder(frame)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		// A frame cut short leaves nothing usable on the stream.
		c.shutdown()
		if frame.written == 0 {
			return errors.Join(ErrUnsent, err)
		}
		return err
	}
	return nil
}

func (c *Conn) shutdown() {
	c.once.Do(func() {
		close(c.done)
		c.mu.Lock()
		pending := c.pending
		c.pending = make(map[string]chan *message)
		c.mu.Unlock()
		for _, ch := range pending {
			select {
			case ch <- &message{Error: &Error{Code: CodeCancelled, Message: CancelledMessage}}:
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
