package workflow

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
	"github.com/sonroyaalmerol/snry-ai-logic/mwp"
)

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	git(t, dir, "-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "init")
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

type hostFixture struct {
	host  *Host
	fake  *acptest.Fake
	mu    sync.Mutex
	muErr error
}

func newFixture(t *testing.T, mutate func(*Options)) *hostFixture {
	t.Helper()
	fakeHost := acptest.NewHost()
	rt, err := agent.New(agent.Options{Starter: fakeHost.Starter(), CancelGrace: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Close() })
	opts := Options{AgentDir: t.TempDir(), Cwd: gitRepo(t)}
	if mutate != nil {
		mutate(&opts)
	}
	host, err := New(context.Background(), rt, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close() })
	fake := fakeHost.Fake()
	if fake == nil {
		t.Fatal("fake agent not started")
	}
	return &hostFixture{host: host, fake: fake}
}

func (f *hostFixture) record(err error) {
	if err == nil {
		return
	}
	f.mu.Lock()
	if f.muErr == nil {
		f.muErr = err
	}
	f.mu.Unlock()
}

func (f *hostFixture) err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.muErr
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func promptText(p acp.PromptParams) string {
	var parts []string
	for _, block := range p.Prompt {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func promptTexts(prompts []acp.PromptParams) []string {
	out := make([]string, 0, len(prompts))
	for _, prompt := range prompts {
		out = append(out, promptText(prompt))
	}
	return out
}

func modeIDs(calls []acp.SetModeParams) []string {
	out := make([]string, 0, len(calls))
	for _, call := range calls {
		out = append(out, call.ModeID)
	}
	return out
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Method string `json:"method"`
}

func writeLine(conn net.Conn, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(conn, "%s\n", data)
	return err
}

func readResponse(reader *bufio.Reader, id int) (rpcResponse, error) {
	want := json.RawMessage(fmt.Sprintf("%d", id))
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return rpcResponse{}, fmt.Errorf("read response %d: %w", id, err)
		}
		var message rpcResponse
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			continue
		}
		if message.Method != "" {
			continue
		}
		if string(message.ID) != string(want) {
			continue
		}
		return message, nil
	}
}

type toolCallResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

func (r toolCallResult) text() string {
	var parts []string
	for _, block := range r.Content {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func bridgeDial(socketPath, token string) (net.Conn, *bufio.Reader, error) {
	var dialer net.Dialer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, nil, fmt.Errorf("dial bridge: %w", err)
	}
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("set deadline: %w", err)
	}
	if _, err := fmt.Fprintf(conn, "%s\n", token); err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("write token: %w", err)
	}
	return conn, bufio.NewReader(conn), nil
}

func callToolErr(socketPath, token, name string, args map[string]any) (toolCallResult, error) {
	conn, reader, err := bridgeDial(socketPath, token)
	if err != nil {
		return toolCallResult{}, err
	}
	defer conn.Close()
	init := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "workflow-test", "version": "1"},
		},
	}
	if err := writeLine(conn, init); err != nil {
		return toolCallResult{}, fmt.Errorf("write initialize: %w", err)
	}
	if response, err := readResponse(reader, 1); err != nil {
		return toolCallResult{}, err
	} else if response.Error != nil {
		return toolCallResult{}, fmt.Errorf("initialize error: %s", response.Error.Message)
	}
	call := map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	}
	if err := writeLine(conn, call); err != nil {
		return toolCallResult{}, fmt.Errorf("write tools/call: %w", err)
	}
	response, err := readResponse(reader, 2)
	if err != nil {
		return toolCallResult{}, err
	}
	if response.Error != nil {
		return toolCallResult{}, fmt.Errorf("tools/call %s error: %s", name, response.Error.Message)
	}
	var result toolCallResult
	if err := json.Unmarshal(response.Result, &result); err != nil {
		return toolCallResult{}, fmt.Errorf("decode tools/call %s: %w", name, err)
	}
	return result, nil
}

func callTool(t *testing.T, socketPath, token, name string, args map[string]any) toolCallResult {
	t.Helper()
	result, err := callToolErr(socketPath, token, name, args)
	if err != nil {
		t.Fatalf("call tool %s: %v", name, err)
	}
	return result
}

func appendReceipt(host *Host, stage string) error {
	marker, ok := mwp.StageMarker(host)
	if !ok {
		return fmt.Errorf("no stage marker")
	}
	host.AppendEntry(mwp.WorkerReceiptType, map[string]any{
		"runId":    marker.ID,
		"stage":    stage,
		"artifact": marker.ID + "-" + stage + ".md",
		"model":    "gemini-4-neon-high",
	})
	return nil
}
