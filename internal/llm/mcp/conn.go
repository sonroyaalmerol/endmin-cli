package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

const (
	clientName = "endmin-cli"
	// codeRejected marks a message that the SDK's transport did not deliver.
	codeRejected = -32005
)

var (
	ErrConnClosed     = errors.New("mcp: connection closed")
	errNotInitialized = errors.New("mcp: connection is not initialized")
)

// Conn calls the tools of a server.
type Conn struct {
	link    *link
	info    ServerInfo
	roots   []string
	session atomic.Pointer[sdk.ClientSession]
}

// NewConn talks to a server over its output and input. It closes both.
func NewConn(r io.ReadCloser, w io.WriteCloser, info ServerInfo) *Conn {
	lines := newStream(r, w, w, r)
	lines.start(r)
	return newConn(lines, info)
}

func newConn(inner sdk.Connection, info ServerInfo) *Conn {
	version := "dev"
	if build, ok := debug.ReadBuildInfo(); ok {
		version = cmp.Or(build.Main.Version, version)
	}
	info = ServerInfo{Name: cmp.Or(info.Name, clientName), Version: cmp.Or(info.Version, version)}
	return &Conn{link: &link{Connection: inner, done: make(chan struct{}), awaited: map[jsonrpc.ID]*exchange{}}, info: info}
}

// SetRoots names the directories the server may work in. It must come before
// Initialize.
func (c *Conn) SetRoots(roots []string) { c.roots = roots }

func (c *Conn) Initialize(ctx context.Context) error {
	if ctx == nil {
		return ErrNilContext
	}
	capabilities := &sdk.ClientCapabilities{}
	if len(c.roots) > 0 {
		capabilities.RootsV2 = &sdk.RootCapabilities{ListChanged: true}
	}
	client := sdk.NewClient(&sdk.Implementation{Name: c.info.Name, Version: c.info.Version}, &sdk.ClientOptions{Capabilities: capabilities})
	for _, root := range c.roots {
		uri := url.URL{Scheme: "file", Path: filepath.ToSlash(root)}
		client.AddRoots(&sdk.Root{URI: uri.String(), Name: filepath.Base(root)})
	}
	asked := &exchange{}
	session, err := client.Connect(context.WithValue(ctx, exchangeKey{}, asked), opened{c.link}, &sdk.ClientSessionOptions{ProtocolVersion: LatestProtocolVersion})
	if err != nil {
		return failure(asked, err)
	}
	c.session.Store(session)
	return nil
}

func (c *Conn) ListTools(ctx context.Context) ([]Tool, error) {
	var tools []Tool
	params := &sdk.ListToolsParams{}
	for {
		var page struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		// The SDK's own result has lost the order of each schema's properties,
		// which is the order a model writes them in.
		err := c.ask(ctx, func(ctx context.Context, session *sdk.ClientSession) error {
			_, err := session.ListTools(ctx, params)
			return err
		}, &page)
		if err != nil {
			return nil, err
		}
		tools = append(tools, page.Tools...)
		if page.NextCursor == "" || page.NextCursor == params.Cursor {
			return tools, nil
		}
		params.Cursor = page.NextCursor
	}
}

func (c *Conn) CallTool(ctx context.Context, name string, args json.RawMessage) (Result, error) {
	if isNull(args) {
		args = json.RawMessage(`{}`)
	}
	var result *sdk.CallToolResult
	err := c.ask(ctx, func(ctx context.Context, session *sdk.ClientSession) (err error) {
		result, err = session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		return err
	}, nil)
	if err != nil {
		return Result{}, err
	}
	// Join returns a single block unchanged and sizes longer results once.
	parts := make([]string, 0, 8)
	var images []llm.Image
	for _, block := range result.Content {
		switch block := block.(type) {
		case *sdk.TextContent:
			// Only empty blocks after the first nonempty one add a newline.
			if block.Text != "" || len(parts) > 0 {
				parts = append(parts, block.Text)
			}
		case *sdk.ImageContent:
			if img, err := llm.PrepareImage(block.Data); err == nil {
				img.MediaType = cmp.Or(img.MediaType, block.MIMEType)
				images = append(images, img)
			}
		}
	}
	return Result{Text: strings.Join(parts, "\n"), IsError: result.IsError, Images: images}, nil
}

// ask makes one request. raw, when not nil, takes the answer as it was sent.
func (c *Conn) ask(ctx context.Context, request func(context.Context, *sdk.ClientSession) error, raw any) error {
	if ctx == nil {
		return ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	session := c.session.Load()
	if session == nil {
		return errNotInitialized
	}
	asked := &exchange{}
	err := request(context.WithValue(ctx, exchangeKey{}, asked), session)
	c.link.forget(asked)
	if err != nil {
		return failure(asked, err)
	}
	if raw == nil {
		return nil
	}
	return json.Unmarshal(asked.result, raw)
}

func (c *Conn) Close() error { return c.link.Close() }

// Done is closed once the connection is: the server went away or Close ran.
func (c *Conn) Done() <-chan struct{} { return c.link.done }

func (c *Conn) Alive() bool {
	select {
	case <-c.link.done:
		return false
	default:
		return true
	}
}

// failure is err without the SDK's wrapping, and marked when asking again
// cannot repeat anything.
func failure(asked *exchange, err error) error {
	if status, ok := errors.AsType[*HTTPError](err); ok {
		return status
	}
	if errors.Is(err, sdk.ErrConnectionClosed) {
		err = fmt.Errorf("%w: %w", ErrConnClosed, err)
	} else if answer, ok := errors.AsType[*Error](err); ok && answer.Code != codeRejected {
		return answer
	}
	if !asked.sent && !errors.Is(err, ErrUnsent) {
		err = errors.Join(ErrUnsent, err)
	}
	return err
}

// exchange follows one request through the SDK, which has no place for either.
type exchange struct {
	id     jsonrpc.ID
	sent   bool
	result json.RawMessage
}

type exchangeKey struct{}

// link is the connection under a session.
type link struct {
	sdk.Connection
	done chan struct{}
	once sync.Once

	mu      sync.Mutex
	awaited map[jsonrpc.ID]*exchange
}

func (l *link) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := l.Connection.Read(ctx)
	if err != nil {
		l.lost()
		return nil, err
	}
	if resp, ok := msg.(*jsonrpc.Response); ok {
		l.mu.Lock()
		if asked := l.awaited[resp.ID]; asked != nil {
			asked.result = resp.Result
		}
		l.mu.Unlock()
	}
	return msg, nil
}

func (l *link) Write(ctx context.Context, msg jsonrpc.Message) error {
	asked, _ := ctx.Value(exchangeKey{}).(*exchange)
	if req, ok := msg.(*jsonrpc.Request); !ok || !req.IsCall() {
		asked = nil
	} else if asked != nil {
		l.mu.Lock()
		asked.id = req.ID
		l.awaited[req.ID] = asked
		l.mu.Unlock()
	}
	err := l.Connection.Write(ctx, msg)
	if asked != nil {
		// The caller may get the reader's error instead of this one.
		asked.sent = !errors.Is(err, ErrUnsent)
	}
	if err != nil && ctx.Err() == nil && !errors.Is(err, &Error{Code: codeRejected}) {
		l.lost()
	}
	return err
}

func (l *link) forget(asked *exchange) {
	l.mu.Lock()
	delete(l.awaited, asked.id)
	l.mu.Unlock()
}

func (l *link) Close() error {
	l.lost()
	return l.Connection.Close()
}

func (l *link) lost() { l.once.Do(func() { close(l.done) }) }
