package external

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"
)

const (
	maxLineBytes        = 16 << 20
	initialLineBuffer   = 64 << 10
	requestIDBase       = 10
	controlWriteTimeout = 250 * time.Millisecond

	methodDescribe       = "driver/describe"
	methodStart          = "driver/start"
	methodSuspend        = "driver/suspend"
	methodResume         = "driver/resume"
	methodExecute        = "driver/execute"
	methodRunCommand     = "driver/runCommand"
	methodOnToolCall     = "driver/onToolCall"
	methodOnInput        = "driver/onInput"
	methodOnSessionStart = "driver/onSessionStart"
	methodOnAgentSettled = "driver/onAgentSettled"
	methodStop           = "driver/stop"
	methodClose          = "driver/close"
	methodCancelRequest  = "$/cancelRequest"
	codeMethodNotFound   = -32601
)

var (
	ErrNilContext       = errors.New("external driver: nil context")
	errConnClosed       = errors.New("external driver: connection closed")
	errMalformedMessage = errors.New("malformed JSON-RPC message")
)

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	return e.Message
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcReply struct {
	result json.RawMessage
	rpcErr *rpcError
	err    error
}

type writeRequest struct {
	payload []byte
	done    chan error
}

type rpcConn struct {
	r io.Reader
	w io.Writer

	writes     chan writeRequest
	cancelWake chan struct{}
	done       chan struct{}
	onEOF      func() error

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan rpcReply
	closed  bool
	fatal   error

	cancelMu sync.Mutex
	cancels  []int64
}

func newRPCConn(r io.Reader, w io.Writer) *rpcConn {
	return &rpcConn{
		r:          r,
		w:          w,
		writes:     make(chan writeRequest),
		cancelWake: make(chan struct{}, 1),
		done:       make(chan struct{}),
		pending:    map[int64]chan rpcReply{},
	}
}

func (c *rpcConn) writeLoop() {
	for {
		if err := c.flushCancels(); err != nil {
			c.failAll(err)
			return
		}
		select {
		case <-c.done:
			return
		case <-c.cancelWake:
		case req := <-c.writes:
			select {
			case <-c.done:
				req.done <- errConnClosed
				return
			default:
			}
			written, err := c.w.Write(req.payload)
			if err == nil && written < len(req.payload) {
				err = io.ErrShortWrite
			}
			req.done <- err
			if err != nil {
				c.failAll(err)
				return
			}
		}
	}
}

func (c *rpcConn) flushCancels() error {
	for {
		id, ok := c.popCancel()
		if !ok {
			return nil
		}
		payload, err := encodeMessage(cancelRequest(id))
		if err != nil {
			return err
		}
		written, err := c.w.Write(payload)
		if err == nil && written < len(payload) {
			err = io.ErrShortWrite
		}
		if err != nil {
			return err
		}
	}
}

func (c *rpcConn) popCancel() (int64, bool) {
	c.cancelMu.Lock()
	defer c.cancelMu.Unlock()
	if len(c.cancels) == 0 {
		return 0, false
	}
	id := c.cancels[0]
	c.cancels = c.cancels[1:]
	if len(c.cancels) == 0 {
		c.cancels = nil
	}
	return id, true
}

func (c *rpcConn) readLoop() {
	scanner := bufio.NewScanner(c.r)
	scanner.Buffer(make([]byte, 0, initialLineBuffer), maxLineBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		c.handleLine(line)
	}
	if err := scanner.Err(); err != nil {
		c.failAll(fmt.Errorf("read JSON-RPC stream: %w", err))
		return
	}
	if c.onEOF != nil {
		c.failAll(c.onEOF())
		return
	}
	c.failAll(errConnClosed)
}

func (c *rpcConn) handleLine(line []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		c.failAll(fmt.Errorf("%w: %v", errMalformedMessage, err))
		return
	}
	if msg.Method != "" {
		if isNullRaw(msg.ID) {
			return
		}
		if _, err := c.writeTimeout(controlWriteTimeout, rpcMessage{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Error:   &rpcError{Code: codeMethodNotFound, Message: "method not found"},
		}); err != nil {
			c.failAll(err)
		}
		return
	}
	if isNullRaw(msg.ID) {
		return
	}
	var id int64
	if err := json.Unmarshal(msg.ID, &id); err != nil {
		c.failAll(fmt.Errorf("%w: id %q: %v", errMalformedMessage, msg.ID, err))
		return
	}
	c.deliver(id, rpcReply{result: msg.Result, rpcErr: msg.Error})
}

func isNullRaw(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func (c *rpcConn) deliver(id int64, reply rpcReply) {
	c.mu.Lock()
	ch := c.pending[id]
	if ch != nil {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if ch != nil {
		select {
		case ch <- reply:
		default:
		}
	}
}

func (c *rpcConn) failAll(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	if err == nil {
		err = errConnClosed
	}
	c.fatal = err
	pending := c.pending
	c.pending = map[int64]chan rpcReply{}
	c.mu.Unlock()
	close(c.done)
	for _, ch := range pending {
		select {
		case ch <- rpcReply{err: err}:
		default:
		}
	}
}

func (c *rpcConn) terminalError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fatal != nil {
		return c.fatal
	}
	return errConnClosed
}

func (c *rpcConn) removePending(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *rpcConn) registerPending() (int64, chan rpcReply, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		err := c.fatal
		if err == nil {
			err = errConnClosed
		}
		return 0, nil, err
	}
	c.nextID++
	id := c.nextID
	ch := make(chan rpcReply, 1)
	c.pending[id] = ch
	return id, ch, nil
}

func (c *rpcConn) startRequest(ctx context.Context, method string, params json.RawMessage) (int64, chan rpcReply, error) {
	return c.beginRequest(method, params, func(msg rpcMessage) (bool, error) { return c.write(ctx, msg) })
}

func (c *rpcConn) startRequestTimeout(timeout time.Duration, method string, params json.RawMessage) (int64, chan rpcReply, error) {
	return c.beginRequest(method, params, func(msg rpcMessage) (bool, error) { return c.writeTimeout(timeout, msg) })
}

func (c *rpcConn) beginRequest(method string, params json.RawMessage, write func(rpcMessage) (bool, error)) (int64, chan rpcReply, error) {
	id, ch, err := c.registerPending()
	if err != nil {
		return 0, nil, err
	}
	request := rpcMessage{
		JSONRPC: "2.0",
		ID:      json.RawMessage(strconv.FormatInt(id, requestIDBase)),
		Method:  method,
		Params:  params,
	}
	queued, err := write(request)
	if err != nil {
		c.removePending(id)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			if queued {
				c.sendCancel(id)
			}
		} else {
			c.failAll(err)
		}
		return 0, nil, err
	}
	return id, ch, nil
}

func (c *rpcConn) call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id, ch, err := c.startRequest(ctx, method, params)
	if err != nil {
		return nil, err
	}
	select {
	case reply := <-ch:
		return reply.resultValue()
	case <-ctx.Done():
		c.removePending(id)
		c.sendCancel(id)
		return nil, ctx.Err()
	}
}

func (c *rpcConn) callTimeout(timeout time.Duration, method string, params json.RawMessage) (json.RawMessage, error) {
	started := time.Now()
	id, ch, err := c.startRequestTimeout(timeout, method, params)
	if err != nil {
		return nil, err
	}
	remaining := timeout - time.Since(started)
	if remaining <= 0 {
		c.removePending(id)
		c.sendCancel(id)
		return nil, context.DeadlineExceeded
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case reply := <-ch:
		return reply.resultValue()
	case <-timer.C:
		c.removePending(id)
		c.sendCancel(id)
		return nil, context.DeadlineExceeded
	}
}

func (r rpcReply) resultValue() (json.RawMessage, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.rpcErr != nil {
		return nil, r.rpcErr
	}
	return r.result, nil
}

func (c *rpcConn) sendCancel(id int64) {
	c.cancelMu.Lock()
	c.cancels = append(c.cancels, id)
	c.cancelMu.Unlock()
	select {
	case c.cancelWake <- struct{}{}:
	default:
	}
}

func cancelRequest(id int64) rpcMessage {
	return rpcMessage{
		JSONRPC: "2.0",
		Method:  methodCancelRequest,
		Params:  json.RawMessage(fmt.Sprintf(`{"id":%d}`, id)),
	}
}

func (c *rpcConn) write(ctx context.Context, msg rpcMessage) (bool, error) {
	payload, err := encodeMessage(msg)
	if err != nil {
		return false, err
	}
	return c.writePayload(payload, ctx.Done(), ctx.Err)
}

func (c *rpcConn) writeTimeout(timeout time.Duration, msg rpcMessage) (bool, error) {
	payload, err := encodeMessage(msg)
	if err != nil {
		return false, err
	}
	expired := make(chan struct{})
	timer := time.AfterFunc(timeout, func() { close(expired) })
	defer timer.Stop()
	return c.writePayload(payload, expired, func() error { return context.DeadlineExceeded })
}

func encodeMessage(msg rpcMessage) ([]byte, error) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return append(payload, '\n'), nil
}

func (c *rpcConn) writePayload(payload []byte, timeout <-chan struct{}, timeoutErr func() error) (bool, error) {
	req := writeRequest{payload: payload, done: make(chan error, 1)}
	select {
	case c.writes <- req:
	case <-timeout:
		return false, timeoutErr()
	case <-c.done:
		return false, c.terminalError()
	}
	select {
	case err := <-req.done:
		return true, err
	case <-timeout:
		return true, timeoutErr()
	case <-c.done:
		return true, c.terminalError()
	}
}
