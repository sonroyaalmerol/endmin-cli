package apiagent_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/apiagent"
)

const (
	envHelperOut    = "APIAGENT_TEST_ENV_OUT"
	envHelperServer = "APIAGENT_TEST_SERVER_ENV"
)

func TestMCPEnvHelperProcess(t *testing.T) {
	path := os.Getenv(envHelperOut)
	if path == "" {
		return
	}
	data := os.Getenv("TMPDIR") + "\n" + os.Getenv(envHelperServer) + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestStarterPassesEnvToMCPDial(t *testing.T) {
	out := filepath.Join(t.TempDir(), "env")
	rt, err := agent.New(t.Context(), agent.Options{
		Starter: apiagent.Starter(apiagent.Options{
			Client:  &fakeCompleter{},
			Models:  []string{"openai/gpt-5"},
			Default: "openai/gpt-5",
		}),
		Env: []string{"TMPDIR=/scratch-tmp"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(ctx); err != nil {
			t.Errorf("close runtime: %v", err)
		}
	})
	_, err = rt.NewSession(t.Context(), agent.SessionOptions{
		Cwd: t.TempDir(),
		McpServers: []acp.McpServer{{
			Name:    "env",
			Command: os.Args[0],
			Args:    []string{"-test.run=TestMCPEnvHelperProcess"},
			Env: []acp.EnvVar{
				{Name: envHelperOut, Value: out},
				{Name: envHelperServer, Value: "server"},
			},
		}},
	})
	if err == nil {
		t.Fatal("expected the helper process to fail the MCP handshake")
	}
	data, readErr := os.ReadFile(out)
	if readErr != nil {
		t.Fatalf("read helper output: %v (session error: %v)", readErr, err)
	}
	if got, want := string(data), "/scratch-tmp\nserver\n"; got != want {
		t.Fatalf("helper env = %q, want %q", got, want)
	}
}
