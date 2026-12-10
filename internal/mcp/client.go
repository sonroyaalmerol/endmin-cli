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
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
)

const (
	clientIDPrefix          = "cli-"
	NotificationInitialized = "notifications/initialized"
)

var (
	ErrConnClosed = errors.New("mcp: connection closed")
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
	var text []byte
	for _, block := range result.Content {
		if block.Type != "text" {
			continue
		}
		if len(text) > 0 {
			text = append(text, '\n')
		}
		text = append(text, block.Text...)
	}
	return Result{Text: string(text), IsError: result.IsError}, nil
}

func (c *Conn) Close() error {
	c.shutdown()
	return c.err
}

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
		return ErrConnClosed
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

func (c *Conn) write(value any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		return ErrConnClosed
	default:
	}
	encoder := json.NewEncoder(c.w)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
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
			err = errors.Join(err, errs.IgnoreClosed(c.w.Close()))
		}
		if closer, ok := c.r.(io.Closer); ok {
			err = errors.Join(err, errs.IgnoreClosed(closer.Close()))
		}
		c.err = err
	})
}
