package mcp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// ErrUnsent means no part of the request reached the transport.
var ErrUnsent = errors.New("mcp: request not sent")

// opened is a connection that is already there, as the transport of a session.
type opened struct{ sdk.Connection }

func (o opened) Connect(context.Context) (sdk.Connection, error) { return o.Connection, nil }

// stream carries one message a line. Unlike the SDK's own, it goes on after a
// line that is not a message, and says when nothing of a message was sent.
type stream struct {
	w        io.Writer
	closers  []io.Closer
	garbled  func(error)
	incoming chan received
	writing  chan struct{}

	reading  sync.WaitGroup
	closed   chan struct{}
	once     sync.Once
	closeErr error
}

type received struct {
	msg jsonrpc.Message
	err error
}

func newStream(r io.Reader, w io.Writer, closers ...io.Closer) *stream {
	return &stream{
		w: w, closers: closers, garbled: func(error) {},
		incoming: make(chan received), writing: make(chan struct{}, 1), closed: make(chan struct{}),
	}
}

// start reads r apart from Read, which must return on Close even when r cannot
// be closed.
func (s *stream) start(r io.Reader) { s.reading.Go(func() { s.pump(r) }) }

func (s *stream) pump(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		msg, err := jsonrpc.DecodeMessage(line)
		if err != nil {
			s.garbled(err)
			continue
		}
		if !s.pass(received{msg: msg}) {
			return
		}
	}
	err := scanner.Err()
	switch {
	case err == nil:
		err = io.EOF
	case errors.Is(err, bufio.ErrTooLong):
		err = fmt.Errorf("mcp: line exceeds %d bytes", maxLineBytes)
	}
	s.pass(received{err: err})
}

func (s *stream) pass(in received) bool {
	select {
	case s.incoming <- in:
		return true
	case <-s.closed:
		return false
	}
}

func (s *stream) Read(ctx context.Context) (jsonrpc.Message, error) {
	select {
	case in := <-s.incoming:
		return in.msg, in.err
	case <-s.closed:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *stream) Write(ctx context.Context, msg jsonrpc.Message) error {
	data, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		return errors.Join(ErrUnsent, err)
	}
	return s.writeLine(ctx, data)
}

func (s *stream) writeLine(ctx context.Context, data []byte) error {
	select {
	case s.writing <- struct{}{}:
	case <-s.closed:
		return errors.Join(ErrUnsent, ErrConnClosed)
	case <-ctx.Done():
		return errors.Join(ErrUnsent, ctx.Err())
	}
	defer func() {
		select {
		case <-s.writing:
		default:
		}
	}()
	select {
	case <-s.closed:
		return errors.Join(ErrUnsent, ErrConnClosed)
	default:
	}
	n, err := s.w.Write(append(data, '\n'))
	if err == nil && n <= len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		return nil
	}
	// A line cut short leaves nothing usable on the stream.
	if closeErr := s.Close(); closeErr != nil {
		err = errors.Join(err, closeErr)
	}
	if n == 0 {
		err = errors.Join(ErrUnsent, err)
	}
	return err
}

func (s *stream) Close() error {
	s.once.Do(func() {
		close(s.closed)
		for _, closer := range s.closers {
			s.closeErr = errors.Join(s.closeErr, base.IgnoreClosed(closer.Close()))
		}
	})
	return s.closeErr
}

func (*stream) SessionID() string { return "" }
