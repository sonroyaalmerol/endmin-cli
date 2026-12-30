// Package jsonrpc asks another program questions over JSON-RPC 2.0. The
// jsonrpc2 library speaks the protocol; this package bounds a write by its
// context, tells the program of a question given up, and keeps the reason a
// connection ended.
package jsonrpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sourcegraph/jsonrpc2"
)

const (
	CodeMethodNotFound = jsonrpc2.CodeMethodNotFound
	CancelMethod       = "$/cancelRequest"
)

// ErrMalformed means that a line is not a JSON-RPC message.
var ErrMalformed = errors.New("malformed JSON-RPC message")

// Error is what the program answers instead of a result.
type Error struct {
	Code    int64  `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// Peer says what to do with what the program sends on its own.
type Peer struct {
	// Answer is the result of a request. A nil Answer knows no method.
	Answer func(method string, params json.RawMessage) any
	// Heard takes a notification, in the order they came.
	Heard func(method string, params json.RawMessage)
	// Ended turns the error that ended reading into the one to report.
	Ended func(error) error
	// Grace is how long a write may go on once its context has ended, before
	// the connection is given up. Without it, the write goes on by itself.
	Grace time.Duration
}

type Conn struct {
	peer    Peer
	rpc     *jsonrpc2.Conn
	sending chan struct{}
	lastID  atomic.Uint64
	done    chan struct{}
	side    sync.WaitGroup

	mu  sync.Mutex
	err error
}

func NewConn(stream jsonrpc2.ObjectStream, peer Peer) *Conn {
	c := &Conn{peer: peer, sending: make(chan struct{}, 1), done: make(chan struct{})}
	c.rpc = jsonrpc2.NewConn(context.Background(), &reader{ObjectStream: stream, conn: c}, c, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))
	return c
}

// reader notes why reading ended, which the library only logs.
type reader struct {
	jsonrpc2.ObjectStream
	conn *Conn
}

func (r *reader) ReadObject(v any) error {
	err := r.ObjectStream.ReadObject(v)
	if err != nil {
		cause := err
		if r.conn.peer.Ended != nil {
			cause = r.conn.peer.Ended(err)
		}
		r.conn.note(cause)
		close(r.conn.done)
	}
	return err
}

// Handle implements jsonrpc2.Handler.
func (c *Conn) Handle(ctx context.Context, rpc *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var params json.RawMessage
	if req.Params != nil {
		params = *req.Params
	}
	if req.Notif {
		if c.peer.Heard != nil {
			c.peer.Heard(req.Method, params)
		}
		return
	}
	c.side.Go(func() {
		var err error
		if c.peer.Answer == nil {
			err = rpc.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: CodeMethodNotFound, Message: "method not found"})
		} else {
			err = rpc.Reply(ctx, req.ID, c.peer.Answer(req.Method, params))
		}
		if err != nil {
			slog.Debug("jsonrpc: answer a request", "method", req.Method, "error", err)
		}
	})
}

// Call returns the result as it was sent.
func (c *Conn) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := jsonrpc2.ID{Num: c.lastID.Add(1)}
	giveUp := func() error {
		return c.rpc.Notify(ctx, CancelMethod, struct {
			ID uint64 `json:"id"`
		}{id.Num})
	}
	var asked jsonrpc2.Waiter
	var late bool
	err := c.write(ctx, func() (err error) {
		if asked, err = c.rpc.DispatchCall(ctx, method, params, jsonrpc2.PickID(id)); err != nil || ctx.Err() == nil {
			return err
		}
		late = true
		return giveUp()
	})
	if err != nil {
		return nil, err
	}
	if late {
		return nil, ctx.Err()
	}
	var result json.RawMessage
	err = asked.Wait(ctx, &result)
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		c.side.Go(func() {
			if err := c.write(context.WithoutCancel(ctx), giveUp); err != nil {
				slog.Debug("jsonrpc: give up a question", "method", method, "error", err)
			}
		})
		return nil, err
	}
	return result, c.explain(err)
}

func (c *Conn) Notify(ctx context.Context, method string, params any) error {
	return c.write(ctx, func() error { return c.rpc.Notify(ctx, method, params) })
}

// write runs send in its turn; the library writes without regard to a context.
func (c *Conn) write(ctx context.Context, send func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case c.sending <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.rpc.DisconnectNotify():
		return c.Err()
	}
	sent := make(chan error, 1)
	c.side.Go(func() {
		err := send()
		select {
		case <-c.sending:
		default:
		}
		sent <- err
	})
	var err error
	select {
	case err = <-sent:
	case <-ctx.Done():
		if c.peer.Grace == 0 {
			return ctx.Err()
		}
		stuck := time.NewTimer(c.peer.Grace)
		defer stuck.Stop()
		select {
		case err = <-sent:
		case <-stuck.C:
			c.Fail(ctx.Err())
			return ctx.Err()
		}
	}
	if err = c.explain(err); err != nil {
		c.Fail(err)
	}
	return err
}

func (c *Conn) explain(err error) error {
	if errors.Is(err, jsonrpc2.ErrClosed) {
		return c.Err()
	}
	if answer, ok := errors.AsType[*jsonrpc2.Error](err); ok {
		return &Error{Code: answer.Code, Message: answer.Message}
	}
	return err
}

// Fail ends the connection and every question on it with cause, unless it has
// already ended.
func (c *Conn) Fail(cause error) {
	c.note(cause)
	if err := c.rpc.Close(); err != nil && !errors.Is(err, jsonrpc2.ErrClosed) {
		slog.Debug("jsonrpc: close the connection", "error", err)
	}
}

func (c *Conn) note(cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = cause
	}
}

// Err is why the connection ended, or nil while it has not.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Done is closed once nothing more is read.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Wait returns once nothing runs for a connection that has ended.
func (c *Conn) Wait() {
	<-c.Done()
	c.side.Wait()
}

// Lines carries one message a line, none longer than limit. It leaves r and w
// open.
func Lines(r io.Reader, w io.Writer, limit int) jsonrpc2.ObjectStream {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, limit)
	return &lines{in: scanner, out: json.NewEncoder(w)}
}

type lines struct {
	in  *bufio.Scanner
	out *json.Encoder
}

func (l *lines) WriteObject(v any) error { return l.out.Encode(v) }

func (l *lines) ReadObject(v any) error {
	for l.in.Scan() {
		line := bytes.TrimSpace(l.in.Bytes())
		if len(line) == 0 {
			continue
		}
		if err := json.Unmarshal(line, v); err != nil {
			return fmt.Errorf("%w: %w", ErrMalformed, err)
		}
		return nil
	}
	if err := l.in.Err(); err != nil {
		return fmt.Errorf("read JSON-RPC stream: %w", err)
	}
	return io.EOF
}

func (*lines) Close() error { return nil }
