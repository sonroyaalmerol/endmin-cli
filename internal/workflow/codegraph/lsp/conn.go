package lsp

import (
	"bufio"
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
	protocolVersion     = "2.0"
	configurationMethod = "workspace/configuration"
	// writeGrace lets a write that is about to end do so when its question is
	// cancelled: half a message would cost the server.
	writeGrace = time.Second
)

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *ResponseError  `json:"error,omitempty"`
}

type ResponseError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *ResponseError) Error() string { return "lsp: " + e.Message }

type conn struct {
	transport io.ReadWriteCloser
	writing   sync.Mutex
	side      sync.WaitGroup

	mu        sync.Mutex
	next      int
	pending   map[string]chan message
	broken    error
	published map[string]chan json.RawMessage
	pushOnly  bool
}

func newConn(life context.Context, transport io.ReadWriteCloser) *conn {
	c := &conn{transport: transport, pending: map[string]chan message{}}
	c.side.Go(func() { c.read(life) })
	return c
}

func (c *conn) read(life context.Context) {
	reader := bufio.NewReader(c.transport)
	for {
		body, err := readFrame(reader)
		var in message
		if err == nil {
			err = json.Unmarshal(body, &in)
		}
		if err != nil {
			c.fail(fmt.Errorf("lsp: the server stopped answering: %w", err))
			return
		}
		switch {
		case in.Method != "" && in.ID != nil:
			c.side.Go(func() { c.answer(life, in) })
		case in.Method == "textDocument/publishDiagnostics":
			var doc struct{ URI string }
			if json.Unmarshal(in.Params, &doc) == nil {
				c.mu.Lock()
				if ch := c.published[doc.URI]; ch != nil {
					select {
					case ch <- in.Params:
					default:
					}
				}
				c.mu.Unlock()
			}
		case in.Method == "":
			c.deliver(in)
		}
	}
}

func (c *conn) answer(ctx context.Context, request message) {
	result := json.RawMessage("null")
	if request.Method == configurationMethod {
		var asked struct{ Items []json.RawMessage }
		if err := json.Unmarshal(request.Params, &asked); err == nil {
			if encoded, err := json.Marshal(make([]*struct{}, len(asked.Items))); err == nil {
				result = encoded
			}
		}
	}
	if err := c.send(ctx, message{ID: request.ID, Result: result}); err != nil {
		c.fail(err)
	}
}

func (c *conn) deliver(reply message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if waiting, ok := c.pending[string(reply.ID)]; ok {
		delete(c.pending, string(reply.ID))
		select {
		case waiting <- reply:
		default:
		}
	}
}

func (c *conn) fail(cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broken == nil {
		c.broken = cause
	}
	for id, waiting := range c.pending {
		delete(c.pending, id)
		close(waiting)
	}
}

func (c *conn) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.broken
}

func (c *conn) send(ctx context.Context, out message) (err error) {
	out.JSONRPC = protocolVersion
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	written := make(chan struct{})
	defer close(written)
	defer context.AfterFunc(ctx, func() {
		stuck := time.NewTimer(writeGrace)
		defer stuck.Stop()
		select {
		case <-written:
		case <-stuck.C:
			c.fail(errors.Join(ctx.Err(), c.transport.Close()))
		}
	})()
	c.writing.Lock()
	defer c.writing.Unlock()
	return writeFrame(c.transport, body)
}

func (c *conn) notify(ctx context.Context, params payload) error {
	encoded, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.send(ctx, message{Method: params.method(), Params: encoded})
}

func (c *conn) call(ctx context.Context, params payload) (json.RawMessage, error) {
	encoded, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	waiting := make(chan message, 1)
	c.mu.Lock()
	if c.broken != nil {
		defer c.mu.Unlock()
		return nil, c.broken
	}
	c.next++
	number := c.next
	id := json.RawMessage(strconv.Itoa(number))
	c.pending[string(id)] = waiting
	c.mu.Unlock()
	if err := c.send(ctx, message{ID: id, Method: params.method(), Params: encoded}); err != nil {
		c.fail(err)
		return nil, err
	}
	select {
	case <-ctx.Done():
		c.side.Go(func() {
			if err := c.notify(context.WithoutCancel(ctx), cancelParams{ID: number}); err != nil {
				c.fail(err)
			}
		})
		return nil, ctx.Err()
	case reply, answered := <-waiting:
		switch {
		case !answered:
			return nil, c.failure()
		case reply.Error != nil:
			return nil, reply.Error
		}
		return reply.Result, nil
	}
}

func (c *conn) close() error {
	err := c.transport.Close()
	c.side.Wait()
	return err
}
