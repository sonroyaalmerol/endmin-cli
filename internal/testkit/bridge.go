package testkit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

type BridgeResult struct {
	Text    string
	IsError bool
}

type bridgeMessage struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Method string `json:"method"`
}

func CallBridge(ctx context.Context, socketPath, token, tool string, args map[string]any) (out BridgeResult, err error) {
	if ctx == nil {
		return BridgeResult{}, errors.New("acptest: nil context")
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, base.BridgeNetwork(socketPath), socketPath)
	if err != nil {
		return BridgeResult{}, fmt.Errorf("dial bridge: %w", err)
	}
	defer base.JoinErr(&err, func() error {
		return base.IgnoreClosed(conn.Close())
	})
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return BridgeResult{}, err
	}
	if _, err := fmt.Fprintf(conn, "%s\n", token); err != nil {
		return BridgeResult{}, fmt.Errorf("write token: %w", err)
	}
	reader := bufio.NewReader(conn)
	init := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "acptest", "version": "1"},
		},
	}
	if _, err := exchange(conn, reader, init, 1); err != nil {
		return BridgeResult{}, fmt.Errorf("initialize: %w", err)
	}
	call := map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": args},
	}
	result, err := exchange(conn, reader, call, 2)
	if err != nil {
		return BridgeResult{}, fmt.Errorf("tools/call %s: %w", tool, err)
	}
	var payload struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(result, &payload); err != nil {
		return BridgeResult{}, err
	}
	out = BridgeResult{IsError: payload.IsError}
	for _, block := range payload.Content {
		if block.Type != "text" {
			continue
		}
		if out.Text != "" {
			out.Text += "\n"
		}
		out.Text += block.Text
	}
	return out, nil
}

func exchange(w io.Writer, reader *bufio.Reader, message any, id int) (json.RawMessage, error) {
	data, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(w, "%s\n", data); err != nil {
		return nil, err
	}
	want := json.RawMessage(fmt.Sprintf("%d", id))
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		var response bridgeMessage
		if err := json.Unmarshal([]byte(line), &response); err != nil {
			continue
		}
		if response.Method != "" || string(response.ID) != string(want) {
			continue
		}
		if response.Error != nil {
			return nil, fmt.Errorf("%s", response.Error.Message)
		}
		return response.Result, nil
	}
}

func BridgeFrom(sessions []acp.NewSessionParams) (string, string, bool) {
	if len(sessions) == 0 {
		return "", "", false
	}
	params := sessions[len(sessions)-1]
	for _, server := range params.McpServers {
		// The main session's server, or one of a worker.
		if server.Name != bridgeServerName && !strings.HasPrefix(server.Name, bridgeServerName+"_") && !strings.HasPrefix(server.Name, "endmin-") {
			continue
		}
		path := ""
		for i, arg := range server.Args {
			if arg == bridgeSocketArg && i+1 < len(server.Args) {
				path = server.Args[i+1]
			}
		}
		token := ""
		for _, env := range server.Env {
			if env.Name == bridgeTokenEnv {
				token = env.Value
			}
		}
		return path, token, path != "" && token != ""
	}
	return "", "", false
}

const (
	bridgeServerName = "workflow"
	bridgeSocketArg  = "--socket"
	bridgeTokenEnv   = "ENDMIN_BRIDGE_TOKEN"
)
