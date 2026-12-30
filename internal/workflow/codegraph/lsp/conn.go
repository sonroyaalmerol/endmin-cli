package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/sourcegraph/jsonrpc2"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/jsonrpc"
)

const (
	configurationMethod = "workspace/configuration"
	// writeGrace lets a write that is about to end do so when its question is
	// cancelled: half a message would cost the server.
	writeGrace = time.Second
)

var errClosed = errors.New("lsp: the connection is closed")

// ResponseError is a server's refusal.
type ResponseError = jsonrpc.Error

type conn struct {
	*jsonrpc.Conn
	transport io.Closer
	pushOnly  bool

	mu        sync.Mutex
	published map[string]chan json.RawMessage
}

func newConn(transport io.ReadWriteCloser) *conn {
	c := &conn{transport: transport}
	c.Conn = jsonrpc.NewConn(jsonrpc2.NewBufferedStream(transport, jsonrpc2.VSCodeObjectCodec{}), jsonrpc.Peer{
		Answer: answer,
		Heard:  c.heard,
		Ended:  func(err error) error { return fmt.Errorf("lsp: the server stopped answering: %w", err) },
		Grace:  writeGrace,
	})
	return c
}

// answer leaves every setting a server asks for at its default.
func answer(method string, params json.RawMessage) any {
	var asked struct{ Items []json.RawMessage }
	if method == configurationMethod && json.Unmarshal(params, &asked) == nil {
		return make([]*struct{}, len(asked.Items))
	}
	return nil
}

func (c *conn) heard(method string, params json.RawMessage) {
	var doc struct{ URI string }
	if method != "textDocument/publishDiagnostics" || json.Unmarshal(params, &doc) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch := c.published[doc.URI]; ch != nil {
		select {
		case ch <- params:
		default:
		}
	}
}

func (c *conn) notify(ctx context.Context, params payload) error {
	return c.Notify(ctx, params.method(), params)
}

func (c *conn) call(ctx context.Context, params payload) (json.RawMessage, error) {
	return c.Call(ctx, params.method(), params)
}

func (c *conn) close() error {
	err := c.transport.Close()
	c.Fail(errClosed)
	c.Wait()
	return err
}
