package acp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
)

type discardWriteCloser struct{}

func (discardWriteCloser) Write(p []byte) (int, error) { return len(p), nil }

func (discardWriteCloser) Close() error { return nil }

type fakeCommand struct {
	once sync.Once
	done chan struct{}
}

func newFakeCommand() *fakeCommand {
	return &fakeCommand{done: make(chan struct{})}
}

func (c *fakeCommand) Wait() error {
	<-c.done
	return nil
}

func (c *fakeCommand) Kill() error {
	c.once.Do(func() { close(c.done) })
	return nil
}

func (c *fakeCommand) Signal(os.Signal) error {
	c.once.Do(func() { close(c.done) })
	return nil
}

func TestSpawnUsesACPArgsAndStarter(t *testing.T) {
	var gotArgs []string
	starter := func(_ context.Context, _ acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		gotArgs = append([]string(nil), args...)
		clientToAgentR, clientToAgentW := io.Pipe()
		agentToClientR, agentToClientW := io.Pipe()
		acptest.New(acp.NewConn(clientToAgentR, agentToClientW))
		return agentToClientR, clientToAgentW, newFakeCommand(), nil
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
	if err := process.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRingBufferKeepsTail(t *testing.T) {
	ring := acp.NewRingBuffer(8)
	ring.Write([]byte("abcdef"))
	ring.Write([]byte("ghij"))
	if ring.String() != "cdefghij" {
		t.Fatalf("ring = %q", ring.String())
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
	conn := acp.NewConn(stdout, stdin)
	t.Cleanup(func() { conn.Close() })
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
	select {
	case <-conn.Done():
	case <-time.After(5 * time.Second):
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
			cfg.Stderr.Write([]byte("boom"))
		}
		return io.NopCloser(strings.NewReader("")), discardWriteCloser{}, newFakeCommand(), nil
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
	if err := process.Close(); err != nil {
		t.Fatal(err)
	}
}
