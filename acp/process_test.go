package acp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSpawnUsesACPArgsAndStarter(t *testing.T) {
	var gotArgs []string
	starter := func(ctx context.Context, _ acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		gotArgs = append([]string(nil), args...)
		clientToAgentR, clientToAgentW := io.Pipe()
		agentToClientR, agentToClientW := io.Pipe()
		testkit.NewFakeACP(acp.NewConn(ctx, clientToAgentR, agentToClientW))
		return agentToClientR, clientToAgentW, testkit.NewCommand(nil), nil
	}
	process, err := acp.Spawn(context.Background(), acp.Config{
		Starter: starter,
		AddDirs: []string{"/tmp/one", "/tmp/two"},
		Handler: acp.ClientHandlers{},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "acp --add-dir /tmp/one --add-dir /tmp/two"
	if strings.Join(gotArgs, " ") != want {
		t.Fatalf("args = %q, want %q", strings.Join(gotArgs, " "), want)
	}
	info, err := process.Agent.Initialize(context.Background(), acp.InitializeParams{})
	if err != nil {
		t.Fatal(err)
	}
	if info.AgentInfo.Name != "acptest" {
		t.Fatalf("agent info = %+v", info.AgentInfo)
	}
	if err := process.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestConfigFlagsDefaultsToACP(t *testing.T) {
	flags := acp.Config{}.Flags()
	if len(flags) != 1 || flags[0] != "acp" {
		t.Fatalf("flags = %v", flags)
	}
}

func TestExecStarterDeliversOutputBeforeDone(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	lines := make([]string, 0, 3)
	for _, text := range []string{"one", "two", "three"} {
		envelope := map[string]any{
			"jsonrpc": "2.0",
			"method":  acp.MethodSessionUpdate,
			"params": map[string]any{
				"sessionId": "s1",
				"update": map[string]any{
					"sessionUpdate": acp.UpdateAgentMessageChunk,
					"content":       map[string]any{"type": "text", "text": text},
				},
			},
		}
		raw, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(raw))
	}
	payload := strings.Join(lines, "\n") + "\n"
	env := append(os.Environ(), "PAYLOAD="+payload)
	stdout, stdin, command, err := acp.ExecStarter(context.Background(), acp.Config{Path: "sh", Env: env}, []string{"-c", `printf '%s' "$PAYLOAD"`})
	if err != nil {
		t.Fatal(err)
	}
	conn := acp.NewConn(t.Context(), stdout, stdin)
	t.Cleanup(func() { testkit.Close(t, conn) })
	var mu sync.Mutex
	var received []string
	conn.SetNotificationHandler(func(_ context.Context, method string, params json.RawMessage) {
		if method != acp.MethodSessionUpdate {
			return
		}
		var envelope acp.SessionUpdateEnvelope
		if err := json.Unmarshal(params, &envelope); err != nil {
			return
		}
		chunk, ok := envelope.Update.AgentMessageChunk()
		if !ok {
			return
		}
		mu.Lock()
		received = append(received, chunk.Content.Text)
		mu.Unlock()
	})
	if err := command.Wait(); err != nil {
		t.Fatal(err)
	}
	doneTimer := time.NewTimer(5 * time.Second)
	defer doneTimer.Stop()
	select {
	case <-conn.Done():
	case <-doneTimer.C:
		t.Fatal("connection did not close after process exit")
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(received, ",") != "one,two,three" {
		t.Fatalf("received = %v", received)
	}
}

func TestSpawnTeesStderrIntoRingAndWriter(t *testing.T) {
	var user bytes.Buffer
	starter := func(_ context.Context, cfg acp.Config, _ []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		if cfg.Stderr != nil {
			_, _ = cfg.Stderr.Write([]byte("boom"))
		}
		return io.NopCloser(strings.NewReader("")), testkit.NopWriteCloser{}, testkit.NewCommand(nil), nil
	}
	process, err := acp.Spawn(context.Background(), acp.Config{Starter: starter, Stderr: &user})
	if err != nil {
		t.Fatal(err)
	}
	if user.String() != "boom" {
		t.Fatalf("user stderr = %q", user.String())
	}
	if process.Stderr.String() != "boom" {
		t.Fatalf("ring stderr = %q", process.Stderr.String())
	}
	if err := process.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type stuckCommand struct {
	done chan struct{}
}

func (c stuckCommand) Wait() error { <-c.done; return nil }

func (c stuckCommand) Kill() error { return nil }

func (c stuckCommand) Signal(os.Signal) error { return nil }

func TestProcessCloseHonoursContext(t *testing.T) {
	command := stuckCommand{done: make(chan struct{})}
	defer close(command.done)
	starter := func(context.Context, acp.Config, []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		return io.NopCloser(strings.NewReader("")), testkit.NopWriteCloser{}, command, nil
	}
	process, err := acp.Spawn(t.Context(), acp.Config{Starter: starter})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := process.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close error = %v, want deadline exceeded", err)
	}
}

const (
	acpHelperEnv     = "ACP_SUBPROCESS_HELPER"
	acpHelperSession = "sub-1"
	acpHelperText    = "hello from subprocess"
)

// TestACPSubprocessHelper is a re-exec helper: the parent test spawns the test
// binary again with acpHelperEnv set so that this function speaks newline
// delimited JSON-RPC 2.0 as an ACP agent over stdin/stdout.
func TestACPSubprocessHelper(t *testing.T) {
	if os.Getenv(acpHelperEnv) != "1" {
		return
	}
	if err := runACPHelper(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "acp subprocess helper: %v\n", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runACPHelper(in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	encoder := json.NewEncoder(out)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(line, &request); err != nil {
			return fmt.Errorf("decode request: %w", err)
		}
		switch request.Method {
		case acp.MethodInitialize:
			if err := writeACPMessage(encoder, request.ID, map[string]any{
				"protocolVersion":   1,
				"agentCapabilities": map[string]any{},
				"agentInfo": map[string]any{
					"name":    "subprocess-helper",
					"version": "1.0",
				},
			}); err != nil {
				return err
			}
		case acp.MethodSessionNew:
			if err := writeACPMessage(encoder, request.ID, map[string]any{
				"sessionId": acpHelperSession,
				"models": map[string]any{
					"currentModelId": "alpha",
					"availableModels": []map[string]any{
						{"modelId": "alpha", "name": "Alpha"},
						{"modelId": "beta", "name": "Beta"},
					},
				},
			}); err != nil {
				return err
			}
		case acp.MethodSessionSetModel:
			if err := writeACPMessage(encoder, request.ID, map[string]any{}); err != nil {
				return err
			}
		case acp.MethodSessionPrompt:
			if err := writeACPNotification(encoder, acp.MethodSessionUpdate, map[string]any{
				"sessionId": acpHelperSession,
				"update": map[string]any{
					"sessionUpdate": acp.UpdateAgentMessageChunk,
					"content":       map[string]any{"type": "text", "text": acpHelperText},
				},
			}); err != nil {
				return err
			}
			if err := writeACPMessage(encoder, request.ID, map[string]any{
				"stopReason": string(acp.StopEndTurn),
			}); err != nil {
				return err
			}
		case acp.MethodSessionCancel:
			// Notification only: nothing to answer.
		default:
			if len(request.ID) == 0 {
				continue
			}
			envelope := map[string]any{
				"jsonrpc": "2.0",
				"id":      request.ID,
				"error": map[string]any{
					"code":    -32601,
					"message": "method not found: " + request.Method,
				},
			}
			if err := encoder.Encode(envelope); err != nil {
				return fmt.Errorf("encode error response: %w", err)
			}
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read stdin: %w", err)
	}
	return nil
}

// writeACPMessage answers a request with a successful result.
func writeACPMessage(encoder *json.Encoder, id json.RawMessage, result any) error {
	envelope := map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
	if err := encoder.Encode(envelope); err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	return nil
}

// writeACPNotification sends a notification that expects no response.
func writeACPNotification(encoder *json.Encoder, method string, params any) error {
	envelope := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if err := encoder.Encode(envelope); err != nil {
		return fmt.Errorf("encode notification: %w", err)
	}
	return nil
}

type acpChunkRecorder struct {
	mu   sync.Mutex
	text strings.Builder
}

func (r *acpChunkRecorder) RequestPermission(context.Context, acp.PermissionRequest) (acp.PermissionOutcome, error) {
	return acp.Cancelled(), nil
}

func (r *acpChunkRecorder) ReadTextFile(context.Context, acp.ReadTextFileParams) (acp.ReadTextFileResult, error) {
	return acp.ReadTextFileResult{}, nil
}

func (r *acpChunkRecorder) WriteTextFile(context.Context, acp.WriteTextFileParams) error {
	return nil
}

func (r *acpChunkRecorder) SessionUpdate(_ context.Context, envelope acp.SessionUpdateEnvelope) {
	chunk, ok := envelope.Update.AgentMessageChunk()
	if !ok {
		return
	}
	r.mu.Lock()
	r.text.WriteString(chunk.Content.Text)
	r.mu.Unlock()
}

func (r *acpChunkRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.String()
}

func TestExecStarterEndToEndSubprocess(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	handler := &acpChunkRecorder{}
	process, err := acp.Spawn(ctx, acp.Config{
		Path:    os.Args[0],
		Args:    []string{"-test.run=^TestACPSubprocessHelper$"},
		RawArgs: true,
		Env:     append(os.Environ(), acpHelperEnv+"=1"),
		Starter: acp.ExecStarter,
		Handler: handler,
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if closed {
			return
		}
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer closeCancel()
		if err := process.Close(closeCtx); err != nil {
			t.Errorf("cleanup close: %v (stderr %q)", err, process.Stderr.String())
		}
	})

	info, err := process.Agent.Initialize(ctx, acp.InitializeParams{})
	if err != nil {
		t.Fatalf("initialize: %v (stderr %q)", err, process.Stderr.String())
	}
	if info.ProtocolVersion != 1 {
		t.Fatalf("protocol version = %d, want 1", info.ProtocolVersion)
	}
	if info.AgentInfo.Name != "subprocess-helper" || info.AgentInfo.Version != "1.0" {
		t.Fatalf("agent info = %+v", info.AgentInfo)
	}

	session, err := process.Agent.NewSession(ctx, acp.NewSessionParams{Cwd: t.TempDir()})
	if err != nil {
		t.Fatalf("new session: %v (stderr %q)", err, process.Stderr.String())
	}
	if session.SessionID != acpHelperSession {
		t.Fatalf("session id = %q, want %q", session.SessionID, acpHelperSession)
	}
	if session.Models == nil {
		t.Fatal("new session did not advertise models")
	}
	if session.Models.CurrentModelID != "alpha" {
		t.Fatalf("current model = %q, want alpha", session.Models.CurrentModelID)
	}
	ids := make([]string, 0, len(session.Models.AvailableModels))
	for _, model := range session.Models.AvailableModels {
		ids = append(ids, model.ModelID)
	}
	if strings.Join(ids, ",") != "alpha,beta" {
		t.Fatalf("available models = %v, want [alpha beta]", ids)
	}

	if err := process.Agent.SetModel(ctx, acpHelperSession, "beta"); err != nil {
		t.Fatalf("set model: %v (stderr %q)", err, process.Stderr.String())
	}

	result, err := process.Agent.Prompt(ctx, acp.PromptParams{
		SessionID: acpHelperSession,
		Prompt:    []acp.ContentBlock{acp.TextBlock("hi")},
	})
	if err != nil {
		t.Fatalf("prompt: %v (stderr %q)", err, process.Stderr.String())
	}
	if result.StopReason != acp.StopEndTurn {
		t.Fatalf("stop reason = %q, want %q", result.StopReason, acp.StopEndTurn)
	}
	if text := handler.String(); !strings.Contains(text, acpHelperText) {
		t.Fatalf("streamed text = %q, want it to contain %q", text, acpHelperText)
	}

	if err := process.Close(ctx); err != nil {
		t.Fatalf("close: %v (stderr %q)", err, process.Stderr.String())
	}
	closed = true
	if err := process.Wait(ctx); err != nil {
		t.Fatalf("child exit: %v (stderr %q)", err, process.Stderr.String())
	}
	select {
	case <-process.Conn.Done():
	case <-ctx.Done():
		t.Fatalf("connection did not close after the child exited (stderr %q)", process.Stderr.String())
	}
}
