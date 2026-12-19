package inprocess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

// errToolServerRestarted says a call was cut off when its server went away.
// The server runs again, but the call may have taken effect, so it is not
// repeated for the model.
var errToolServerRestarted = errors.New("the tool server went away during the call and was started again; check whether the call took effect before running it again")

// call runs one tool. A server whose connection closed, say because a command
// killed its process, is started again, so one lost connection does not fail
// every later call of the session. A read is repeated on the new connection;
// a write is repeated only when no bytes were sent.
func (s *serverConnection) call(ctx context.Context, name string, args json.RawMessage, readOnly bool) (mcp.Result, error) {
	conn, err := s.live(ctx)
	if err != nil {
		return mcp.Result{}, err
	}
	result, err := conn.CallTool(ctx, name, args)
	if err == nil || ctx.Err() != nil || !isDone(conn) {
		return result, err
	}
	again, redialErr := s.live(ctx)
	if redialErr != nil {
		return mcp.Result{}, errors.Join(err, redialErr)
	}
	if !readOnly && !errors.Is(err, mcp.ErrUnsent) {
		return mcp.Result{}, fmt.Errorf("%w: %w", err, errToolServerRestarted)
	}
	return again.CallTool(ctx, name, args)
}

// live is the server's connection, started again when the last one closed.
func (s *serverConnection) live(ctx context.Context) (*mcp.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, mcp.ErrConnClosed
	}
	if !isDone(s.conn) || s.redial == nil {
		return s.conn, nil
	}
	if err := s.closer(); err != nil {
		s.log.Debug("agent: release the closed tool server", "server", s.name, "error", err)
	}
	conn, closer, err := s.redial(ctx)
	if err != nil {
		return nil, fmt.Errorf("start the tool server %s again: %w", s.name, err)
	}
	s.log.Warn("agent: the tool server's connection closed; started it again", "server", s.name)
	s.conn, s.closer = conn, closer
	return conn, nil
}

func (s *serverConnection) close() error {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		conn, closer := s.conn, s.closer
		s.mu.Unlock()
		s.err = errors.Join(closer(), conn.Close())
	})
	return s.err
}

func isDone(conn *mcp.Conn) bool {
	select {
	case <-conn.Done():
		return true
	default:
		return false
	}
}
