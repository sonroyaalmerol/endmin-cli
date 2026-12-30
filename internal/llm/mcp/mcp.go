// Package mcp is the MCP protocol: the server that offers tools to an agent
// process, the client connection that calls another server, and the tool
// types they exchange. The official SDK speaks the protocol; this package
// keeps the order of calls, the tools as they are now, and their schemas as
// they were written.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

const (
	CodeParseError    = jsonrpc.CodeParseError
	CodeInvalidParams = jsonrpc.CodeInvalidParams
	CodeCancelled     = -32800

	// LatestProtocolVersion is the newest version with a session. Later ones
	// drop the answer to a cancelled call, which agents wait for.
	LatestProtocolVersion = "2025-11-25"

	alwaysLoadKey = "antigravity/alwaysLoad"
	maxLineBytes  = 16 << 20
)

var protocolVersions = []string{LatestProtocolVersion, "2025-06-18", "2025-03-26", "2024-11-05"}

var ErrNilContext = errors.New("mcp: nil context")

// Error is what a server answers instead of a result.
type Error = jsonrpc.Error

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

func isNull(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}
