package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"

	"github.com/sonroyaalmerol/snry-agy/internal/errs"
)

type RequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError)

type NotificationHandler func(ctx context.Context, method string, params json.RawMessage)

type envelope struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *RPCError        `json:"error,omitempty"`
}

type callResult struct {
	result json.RawMessage
	err    error
}

type Conn struct {
	r         io.Reader
	w         io.WriteCloser
	writeCh   chan []byte
	done      chan struct{}
	closeOnce sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	waitOnce  sync.Once
	waited    chan struct{}

	mu       sync.Mutex
	nextID   int64
	pending  map[int64]chan callResult
	requests RequestHandler
	notifies NotificationHandler
	onError  func(error)
}

func NewConn(ctx context.Context, r io.Reader, w io.WriteCloser) *Conn {
	connCtx, cancel := context.WithCancel(ctx)
	c := &Conn{
		r:       r,
		w:       w,
		writeCh: make(chan []byte, 64),
		done:    make(chan struct{}),
		ctx:     connCtx,
		cancel:  cancel,
		pending: make(map[int64]chan callResult),
		waited:  make(chan struct{}),
	}
	c.wg.Go(c.readLoop)
	c.wg.Go(c.writeLoop)
	return c
}

func (c *Conn) Wait(ctx context.Context) error {
	c.waitOnce.Do(func() {
		go func() {
			c.wg.Wait()
			close(c.waited)
		}()
	})
	select {
	case <-c.waited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Conn) SetRequestHandler(h RequestHandler) {
	c.mu.Lock()
	c.requests = h
	c.mu.Unlock()
}

func (c *Conn) SetNotificationHandler(h NotificationHandler) {
	c.mu.Lock()
	c.notifies = h
	c.mu.Unlock()
}

func (c *Conn) OnError(fn func(error)) {
	c.mu.Lock()
	c.onError = fn
	c.mu.Unlock()
}

func (c *Conn) Done() <-chan struct{} {
	return c.done
}

func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	rawParams, err := marshalValue(params)
	if err != nil {
		return err
	}
	id := c.allocateID()
	rawID := json.RawMessage(strconv.FormatInt(id, 10))
	ch := make(chan callResult, 1)
	select {
	case <-c.done:
		return ErrClosed
	default:
	}
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	env := envelope{JSONRPC: "2.0", ID: &rawID, Method: method, Params: rawParams}
	if err := c.send(env); err != nil {
		c.forget(id)
		return err
	}
	select {
	case res := <-ch:
		if res.err != nil {
			return res.err
		}
		if result != nil && len(res.result) > 0 {
			if err := json.Unmarshal(res.result, result); err != nil {
				return err
			}
		}
		return nil
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	case <-c.done:
		c.forget(id)
		return ErrClosed
	}
}

func (c *Conn) Notify(method string, params any) error {
	rawParams, err := marshalValue(params)
	if err != nil {
		return err
	}
	return c.send(envelope{JSONRPC: "2.0", Method: method, Params: rawParams})
}

func (c *Conn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.cancel()
		close(c.done)
		c.failPending(ErrClosed)
		if c.w != nil {
			err = c.w.Close()
		}
	})
	return err
}

func (c *Conn) allocateID() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return c.nextID
}

func (c *Conn) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Conn) failPending(err error) {
	c.mu.Lock()
	pending := c.pending
	c.pending = make(map[int64]chan callResult)
	c.mu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- callResult{err: err}:
		default:
		}
	}
}

func (c *Conn) send(env envelope) error {
	line, err := json.Marshal(env)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	select {
	case c.writeCh <- line:
		return nil
	case <-c.done:
		return ErrClosed
	}
}

func (c *Conn) report(err error) {
	c.mu.Lock()
	fn := c.onError
	c.mu.Unlock()
	if fn != nil {
		fn(err)
	}
}

func (c *Conn) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case line := <-c.writeCh:
			if _, err := c.w.Write(line); err != nil {
				c.report(err)
				if closeErr := errs.IgnoreClosed(c.Close()); closeErr != nil {
					c.report(closeErr)
				}
				return
			}
		}
	}
}

func (c *Conn) readLoop() {
	defer func() {
		if err := errs.IgnoreClosed(c.Close()); err != nil {
			c.report(err)
		}
	}()
	reader := bufio.NewReader(c.r)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimSpace(line)
			if len(line) > 0 {
				c.handleLine(line)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, context.Canceled) {
				c.report(err)
			}
			return
		}
	}
}

func (c *Conn) handleLine(line []byte) {
	var env envelope
	if err := json.Unmarshal(line, &env); err != nil {
		c.report(err)
		return
	}
	if env.Method != "" {
		if env.ID != nil {
			id := append(json.RawMessage(nil), (*env.ID)...)
			method := env.Method
			params := env.Params
			c.wg.Go(func() {
				c.serveRequest(id, method, params)
			})
			return
		}
		c.mu.Lock()
		h := c.notifies
		c.mu.Unlock()
		if h != nil {
			h(c.ctx, env.Method, env.Params)
		}
		return
	}
	if env.ID == nil {
		c.report(errors.New("acp: response without id"))
		return
	}
	id, err := strconv.ParseInt(string(*env.ID), 10, 64)
	if err != nil {
		c.report(err)
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch == nil {
		return
	}
	if env.Error != nil {
		select {
		case ch <- callResult{err: env.Error}:
		case <-c.done:
		}
		return
	}
	select {
	case ch <- callResult{result: env.Result}:
	case <-c.done:
	}
}

func (c *Conn) serveRequest(id json.RawMessage, method string, params json.RawMessage) {
	c.mu.Lock()
	h := c.requests
	c.mu.Unlock()
	var result any = struct{}{}
	var rpcErr *RPCError
	if h == nil {
		rpcErr = errorf(CodeMethodNotFound, "method not found: %s", method)
	} else {
		result, rpcErr = h(c.ctx, method, params)
	}
	resp := envelope{JSONRPC: "2.0", ID: &id}
	if rpcErr != nil {
		resp.Error = rpcErr
	} else {
		raw, err := json.Marshal(result)
		if err != nil {
			resp.Error = errorf(CodeInternalError, "%s", err.Error())
		} else {
			resp.Result = raw
		}
	}
	if err := c.send(resp); err != nil {
		c.report(err)
	}
}

func marshalValue(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return raw, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return raw, nil
}
