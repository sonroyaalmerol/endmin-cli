// Package streamhttp implements the MCP Streamable HTTP client transport.
package streamhttp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

const (
	maxLineBytes       = 16 << 20
	maxBodyBytes       = 16 << 20
	errorBodyBytes     = 4096
	initialBufferBytes = 64 << 10
	sessionHeader      = "Mcp-Session-Id"
	protocolHeader     = "MCP-Protocol-Version"
	contentTypeJSON    = "application/json"
	contentTypeSSE     = "text/event-stream"
	nullJSON           = "null"
	clientName         = "endmin-cli"
	closeTimeout       = 2 * time.Second
)

var (
	ErrNoResponse       = errors.New("mcp: event stream ended without a response")
	ErrResponseTooLarge = errors.New("mcp: response exceeds size limit")
)

type HTTPError struct {
	StatusCode int
	Status     string
	Body       string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("mcp: HTTP %s", e.Status)
	}
	return fmt.Sprintf("mcp: HTTP %s: %s", e.Status, e.Body)
}

type Client struct {
	endpoint string
	headers  http.Header
	http     *http.Client

	mu      sync.Mutex
	session string
	nextID  atomic.Int64
}

func New(endpoint string, headers map[string]string, httpClient *http.Client) (*Client, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("mcp: invalid endpoint: %w", err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("mcp: invalid endpoint %q: must be an http or https URL", endpoint)
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	custom := make(http.Header, len(headers))
	for key, value := range headers {
		custom.Set(key, value)
	}
	return &Client{endpoint: endpoint, headers: custom, http: httpClient}, nil
}

func (c *Client) Initialize(ctx context.Context) error {
	params, err := json.Marshal(initializeParams{ProtocolVersion: mcp.LatestProtocolVersion, Capabilities: json.RawMessage(`{}`), ClientInfo: clientInfo()})
	if err != nil {
		return err
	}
	raw, err := c.request(ctx, mcp.MethodInitialize, params)
	if err != nil {
		return err
	}
	result, err := requiredResult(raw, mcp.MethodInitialize)
	if err != nil {
		return err
	}
	var parsed initializeResult
	if err := json.Unmarshal(result, &parsed); err != nil {
		return fmt.Errorf("mcp: %s: %w", mcp.MethodInitialize, err)
	}
	return c.notify(ctx, mcp.NotificationInitialized)
}

func (c *Client) ListTools(ctx context.Context) ([]mcp.Tool, error) {
	raw, err := c.request(ctx, mcp.MethodToolsList, nil)
	if err != nil {
		return nil, err
	}
	result, err := requiredResult(raw, mcp.MethodToolsList)
	if err != nil {
		return nil, err
	}
	var parsed toolsListResult
	if err := json.Unmarshal(result, &parsed); err != nil {
		return nil, fmt.Errorf("mcp: %s: %w", mcp.MethodToolsList, err)
	}
	return parsed.Tools, nil
}

func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte(nullJSON)) {
		args = json.RawMessage(`{}`)
	}
	params, err := json.Marshal(callParams{Name: name, Arguments: args})
	if err != nil {
		return mcp.Result{}, err
	}
	raw, err := c.request(ctx, mcp.MethodToolsCall, params)
	if err != nil {
		return mcp.Result{}, err
	}
	result, err := requiredResult(raw, mcp.MethodToolsCall)
	if err != nil {
		return mcp.Result{}, err
	}
	var parsed callResult
	if err := json.Unmarshal(result, &parsed); err != nil {
		return mcp.Result{}, fmt.Errorf("mcp: %s: %w", mcp.MethodToolsCall, err)
	}
	parts := make([]string, 0, len(parsed.Content))
	var images []llm.Image
	for _, block := range parsed.Content {
		switch block.Type {
		case "text":
			if block.Text != "" || len(parts) > 0 {
				parts = append(parts, block.Text)
			}
		case "image":
			if img, err := llm.DecodeImage(block.MimeType, block.Data); err == nil {
				images = append(images, img)
			}
		}
	}
	return mcp.Result{Text: strings.Join(parts, "\n"), IsError: parsed.IsError, Images: images}, nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	session := c.session
	c.session = ""
	c.mu.Unlock()
	if session == "" {
		return nil
	}
	req, err := http.NewRequest(http.MethodDelete, c.endpoint, nil)
	if err != nil {
		return nil
	}
	req.Header = c.headers.Clone()
	req.Header.Set(sessionHeader, session)
	req.Header.Set(protocolHeader, mcp.LatestProtocolVersion)
	client := *c.http
	if client.Timeout == 0 || client.Timeout > closeTimeout {
		client.Timeout = closeTimeout
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	return base.IgnoreClosed(resp.Body.Close())
}

type initializeParams struct {
	ProtocolVersion string          `json:"protocolVersion"`
	Capabilities    json.RawMessage `json:"capabilities"`
	ClientInfo      mcp.ServerInfo  `json:"clientInfo"`
}

func clientInfo() mcp.ServerInfo {
	version := "dev"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		version = info.Main.Version
	}
	return mcp.ServerInfo{Name: clientName, Version: version}
}

type serverCapabilities struct {
	Tools struct{} `json:"tools"`
}

type initializeResult struct {
	ProtocolVersion string             `json:"protocolVersion"`
	Capabilities    serverCapabilities `json:"capabilities"`
	ServerInfo      mcp.ServerInfo     `json:"serverInfo"`
}

type toolsListResult struct {
	Tools []mcp.Tool `json:"tools"`
}

type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type contentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type callResult struct {
	Content []contentBlock `json:"content"`
	IsError bool           `json:"isError,omitempty"`
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *mcp.Error      `json:"error,omitempty"`
}

func (c *Client) post(ctx context.Context, payload rpcRequest) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = c.headers.Clone()
	req.Header.Set("Content-Type", contentTypeJSON)
	req.Header.Set("Accept", contentTypeJSON+", "+contentTypeSSE)
	req.Header.Set(protocolHeader, mcp.LatestProtocolVersion)
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	if session != "" {
		req.Header.Set(sessionHeader, session)
	}
	return c.http.Do(req)
}

func (c *Client) request(ctx context.Context, method string, params json.RawMessage) (result json.RawMessage, err error) {
	if ctx == nil {
		return nil, mcp.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := c.nextID.Add(1)
	rawID := json.RawMessage(fmt.Sprintf("%d", id))
	resp, err := c.post(ctx, rpcRequest{JSONRPC: "2.0", ID: rawID, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, func() error { return resp.Body.Close() })
	c.observeSession(resp.Header.Get(sessionHeader))
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, statusError(resp)
	}
	mediaType, _, mediaErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaErr == nil && strings.EqualFold(mediaType, contentTypeSSE) {
		return readSSE(resp.Body, id, method)
	}
	return readJSON(resp.Body, id, method)
}

func (c *Client) notify(ctx context.Context, method string) (err error) {
	if ctx == nil {
		return mcp.ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := c.post(ctx, rpcRequest{JSONRPC: "2.0", Method: method})
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, func() error { return resp.Body.Close() })
	c.observeSession(resp.Header.Get(sessionHeader))
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return statusError(resp)
	}
	return nil
}

func (c *Client) observeSession(id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	c.session = id
	c.mu.Unlock()
}

func statusError(resp *http.Response) error {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, errorBodyBytes))
	if err != nil {
		return &HTTPError{StatusCode: resp.StatusCode, Status: resp.Status}
	}
	return &HTTPError{StatusCode: resp.StatusCode, Status: resp.Status, Body: strings.TrimSpace(string(raw))}
}

func readJSON(r io.Reader, id int64, method string) (json.RawMessage, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBodyBytes {
		return nil, fmt.Errorf("mcp: %s: %w: %d bytes", method, ErrResponseTooLarge, maxBodyBytes)
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, fmt.Errorf("mcp: %s: empty response", method)
	}
	var msg rpcMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, fmt.Errorf("mcp: %s: %w", method, err)
	}
	matched, err := matchingReply(&msg, id)
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, fmt.Errorf("mcp: %s: response did not match request id %d", method, id)
	}
	return msg.Result, nil
}

func readSSE(r io.Reader, id int64, method string) (json.RawMessage, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, initialBufferBytes), maxLineBytes)
	var eventData []string
	total := 0
	flush := func() (bool, json.RawMessage, error) {
		if len(eventData) == 0 {
			return false, nil, nil
		}
		payload := strings.Join(eventData, "\n")
		eventData = eventData[:0]
		if strings.TrimSpace(payload) == "" {
			return false, nil, nil
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(payload), &msg); err != nil {
			return false, nil, fmt.Errorf("mcp: %s: %w", method, err)
		}
		matched, err := matchingReply(&msg, id)
		if err != nil {
			return true, nil, err
		}
		if !matched {
			return false, nil, nil
		}
		return true, msg.Result, nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		total += len(line) + 1
		if total > maxBodyBytes {
			return nil, fmt.Errorf("mcp: %s: %w: %d bytes", method, ErrResponseTooLarge, maxBodyBytes)
		}
		if line == "" {
			found, result, err := flush()
			if err != nil {
				return nil, err
			}
			if found {
				return result, nil
			}
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		value := strings.TrimPrefix(line, "data:")
		if strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		eventData = append(eventData, value)
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, fmt.Errorf("mcp: %s: %w: line of %d bytes", method, ErrResponseTooLarge, maxLineBytes)
		}
		return nil, err
	}
	found, result, err := flush()
	if err != nil {
		return nil, err
	}
	if found {
		return result, nil
	}
	return nil, fmt.Errorf("mcp: %s: %w", method, ErrNoResponse)
}

func matchingReply(msg *rpcMessage, id int64) (bool, error) {
	if msg.Method != "" {
		return false, nil
	}
	trimmed := bytes.TrimSpace(msg.ID)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte(nullJSON)) {
		if msg.Error != nil {
			return true, msg.Error
		}
		return false, nil
	}
	if !matchesID(trimmed, id) {
		return false, nil
	}
	if msg.Error != nil {
		return true, msg.Error
	}
	return true, nil
}

func matchesID(raw json.RawMessage, id int64) bool {
	text := fmt.Sprintf("%d", id)
	if string(raw) == text {
		return true
	}
	var value string
	if err := json.Unmarshal(raw, &value); err == nil {
		return value == text
	}
	return false
}

func requiredResult(raw json.RawMessage, method string) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte(nullJSON)) {
		return nil, fmt.Errorf("mcp: %s: response carries no result", method)
	}
	return trimmed, nil
}
