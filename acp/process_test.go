package acp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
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
