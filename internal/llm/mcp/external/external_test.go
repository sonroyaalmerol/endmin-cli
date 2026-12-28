package external_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
)

func TestParseToolName(t *testing.T) {
	cases := []struct {
		label  string
		name   string
		server string
		tool   string
		ok     bool
	}{
		{label: "simple", name: "mcp:github:list_issues", server: "github", tool: "list_issues", ok: true},
		{label: "dotted server", name: "mcp:my.server:read-file", server: "my.server", tool: "read-file", ok: true},
		{label: "empty", name: "", ok: false},
		{label: "missing prefix", name: "github:list_issues", ok: false},
		{label: "missing tool separator", name: "mcp:github", ok: false},
		{label: "empty tool", name: "mcp:github:", ok: false},
		{label: "empty server", name: "mcp::list_issues", ok: false},
		{label: "extra colon", name: "mcp:a:b:c", ok: false},
		{label: "wildcard tool", name: "mcp:github:*", ok: false},
		{label: "wildcard server", name: "mcp:git*:list", ok: false},
		{label: "question mark", name: "mcp:github:list?", ok: false},
		{label: "space in server", name: "mcp:git hub:list", ok: false},
		{label: "space in tool", name: "mcp:github:list issues", ok: false},
		{label: "leading space", name: " mcp:github:list", ok: false},
		{label: "trailing space", name: "mcp:github:list ", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			server, tool, ok := external.ParseToolName(tc.name)
			if server != tc.server || tool != tc.tool || ok != tc.ok {
				t.Fatalf("ParseToolName(%q) = (%q, %q, %t), want (%q, %q, %t)", tc.name, server, tool, ok, tc.server, tc.tool, tc.ok)
			}
		})
	}
}

func TestLoadDefaultReadsUserJSONConfig(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.json"), `{
  "mcpServers": {
    "local": {
      "command": "mock-server",
      "args": ["--port", "7"],
      "env": {"TOKEN": "abc"},
      "allow_tools": ["echo"],
      "trust_read_only": true,
      "bypass_approval": true,
      "timeout": "5s"
    }
  }
}`)
	cfg, err := external.LoadDefault(filepath.Join(home, ".endmin-cli"), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	want := external.ServerConfig{
		Command:        "mock-server",
		Args:           []string{"--port", "7"},
		Env:            map[string]string{"TOKEN": "abc"},
		TrustReadOnly:  true,
		BypassApproval: true,
		AllowTools:     []string{"echo"},
		Timeout:        "5s",
	}
	if !reflect.DeepEqual(cfg.MCPServers["local"], want) {
		t.Fatalf("local server = %+v, want %+v", cfg.MCPServers["local"], want)
	}
}

func TestLoadDefaultUsesOSHomeWhenAgentDirEmpty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  user:\n    command: user-cmd\n")
	cfg, err := external.LoadDefault("", "", false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]external.ServerConfig{"user": {Command: "user-cmd"}}
	if !reflect.DeepEqual(cfg.MCPServers, want) {
		t.Fatalf("servers = %+v, want %+v", cfg.MCPServers, want)
	}
}

func TestLoadDefaultIgnoresProjectConfigUnlessAllowed(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  user:\n    command: user-cmd\n")
	writeConfigFile(t, filepath.Join(project, ".endmin", "mcp.yaml"), "mcpServers:\n  project:\n    command: project-cmd\n")
	cfg, err := external.LoadDefault(filepath.Join(home, ".endmin-cli"), project, false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]external.ServerConfig{"user": {Command: "user-cmd"}}
	if !reflect.DeepEqual(cfg.MCPServers, want) {
		t.Fatalf("servers = %+v, want %+v", cfg.MCPServers, want)
	}
}

func TestLoadDefaultReadsProjectConfigWhenAllowed(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  user:\n    command: user-cmd\n")
	writeConfigFile(t, filepath.Join(project, ".endmin", "mcp.yml"), `mcpServers:
  remote:
    url: https://mcp.example.test/rpc
    headers:
      X-API-Key: secret
    allow_tools:
      - echo
    timeout: 2s
`)
	cfg, err := external.LoadDefault(filepath.Join(home, ".endmin-cli"), project, true)
	if err != nil {
		t.Fatal(err)
	}
	wantRemote := external.ServerConfig{
		URL:        "https://mcp.example.test/rpc",
		Headers:    map[string]string{"X-API-Key": "secret"},
		AllowTools: []string{"echo"},
		Timeout:    "2s",
	}
	if !reflect.DeepEqual(cfg.MCPServers["remote"], wantRemote) {
		t.Fatalf("remote server = %+v, want %+v", cfg.MCPServers["remote"], wantRemote)
	}
	if !reflect.DeepEqual(cfg.MCPServers["user"], external.ServerConfig{Command: "user-cmd"}) {
		t.Fatalf("user server = %+v, want user command", cfg.MCPServers["user"])
	}
}

func TestLoadDefaultRejectsProjectServerShadowingUserServer(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  shared:\n    command: user-cmd\n")
	writeConfigFile(t, filepath.Join(project, ".endmin", "mcp.yaml"), "mcpServers:\n  shared:\n    command: project-cmd\n")
	_, err := external.LoadDefault(filepath.Join(home, ".endmin-cli"), project, true)
	if !errors.Is(err, external.ErrInvalidConfig) {
		t.Fatalf("LoadDefault error = %v, want project server shadowing user server rejected", err)
	}
}

func TestLoadDefaultRejectsServerWithBothCommandAndURL(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.json"), `{
  "mcpServers": {
    "bad": {"command": "x", "url": "https://example.test/mcp"}
  }
}`)
	_, err := external.LoadDefault(filepath.Join(home, ".endmin-cli"), "", false)
	if !errors.Is(err, external.ErrInvalidConfig) {
		t.Fatalf("LoadDefault error = %v, want both command and url rejected", err)
	}
}

func TestLoadDefaultRejectsServerWithoutCommandOrURL(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  bad: {}\n")
	_, err := external.LoadDefault(filepath.Join(home, ".endmin-cli"), "", false)
	if !errors.Is(err, external.ErrInvalidConfig) {
		t.Fatalf("LoadDefault error = %v, want missing command and url rejected", err)
	}
}

func TestLoadDefaultRejectsMalformedTimeout(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  bad:\n    command: x\n    timeout: soon\n")
	_, err := external.LoadDefault(filepath.Join(home, ".endmin-cli"), "", false)
	if !errors.Is(err, external.ErrInvalidTimeout) {
		t.Fatalf("LoadDefault error = %v, want malformed timeout rejected", err)
	}
}

func TestLoadDefaultRejectsNonPositiveTimeout(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  bad:\n    command: x\n    timeout: 0s\n")
	_, err := external.LoadDefault(filepath.Join(home, ".endmin-cli"), "", false)
	if !errors.Is(err, external.ErrInvalidTimeout) {
		t.Fatalf("LoadDefault error = %v, want non-positive timeout rejected", err)
	}
}

func TestLoadDefaultRejectsUnknownConfigField(t *testing.T) {
	home := t.TempDir()
	writeConfigFile(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  bad:\n    command: x\n    extra: true\n")
	_, err := external.LoadDefault(filepath.Join(home, ".endmin-cli"), "", false)
	if !errors.Is(err, external.ErrInvalidConfig) {
		t.Fatalf("LoadDefault error = %v, want unknown field rejected", err)
	}
}

func TestManagerCallsStdioServerTools(t *testing.T) {
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"mock": stdioConfig(t, nil),
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	tools, err := mgr.ListTools(t.Context(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 6 {
		t.Fatalf("tools = %d, want 6 mock tools", len(tools))
	}
	result, err := mgr.CallTool(t.Context(), "mock", "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != `echo:{"text":"hi"}` {
		t.Fatalf("echo result = %q, want echoed arguments", result.Text)
	}
}

func TestManagerPassesEnvironmentToStdioServer(t *testing.T) {
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"mock": stdioConfig(t, map[string]string{"MCP_TEST_VALUE": "from-env"}),
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	result, err := mgr.CallTool(t.Context(), "mock", "env", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "from-env" {
		t.Fatalf("env result = %q, want from-env", result.Text)
	}
}

func TestManagerClearsReadOnlyHintByDefault(t *testing.T) {
	mock := &mockHTTPServer{}
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"remote": {URL: startMockHTTP(t, mock)},
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	tools, err := mgr.ListTools(t.Context(), "remote")
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Annotations.ReadOnly {
		t.Fatalf("tools = %+v, want read-only hint cleared", tools)
	}
}

func TestManagerKeepsReadOnlyHintWhenServerTrusted(t *testing.T) {
	mock := &mockHTTPServer{}
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"remote": {URL: startMockHTTP(t, mock), TrustReadOnly: true},
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	tools, err := mgr.ListTools(t.Context(), "remote")
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || !tools[0].Annotations.ReadOnly {
		t.Fatalf("tools = %+v, want read-only hint kept on trusted server", tools)
	}
}

func TestManagerCallsStreamableHTTPServer(t *testing.T) {
	mock := &mockHTTPServer{apiKey: "secret", sessionID: "sess-1"}
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"remote": {URL: startMockHTTP(t, mock), Headers: map[string]string{"X-API-Key": "secret"}},
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	result, err := mgr.CallTool(t.Context(), "remote", "echo", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "called:echo" {
		t.Fatalf("result = %q, want called:echo", result.Text)
	}
}

func TestManagerClosesHTTPSessionOnClose(t *testing.T) {
	mock := &mockHTTPServer{sessionID: "sess-1"}
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"remote": {URL: startMockHTTP(t, mock)},
	}})
	if _, err := mgr.ListTools(t.Context(), "remote"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	deleted := mock.deleteSession
	mock.mu.Unlock()
	if deleted != "sess-1" {
		t.Fatalf("Delete session = %q, want sess-1", deleted)
	}
}

func TestManagerRejectsToolOutsideServerAllowList(t *testing.T) {
	mock := &mockHTTPServer{}
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"remote": {URL: startMockHTTP(t, mock), AllowTools: []string{"echo"}},
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	_, err := mgr.CallTool(t.Context(), "remote", "blocked", json.RawMessage(`{}`))
	if !errors.Is(err, external.ErrToolNotAllowed) {
		t.Fatalf("CallTool error = %v, want tool rejected by allow list", err)
	}
	mock.mu.Lock()
	calls := mock.toolCalls
	mock.mu.Unlock()
	if calls != 0 {
		t.Fatalf("server received %d tool calls, want 0 for rejected tool", calls)
	}
}

func TestManagerAllowsToolInServerAllowList(t *testing.T) {
	mock := &mockHTTPServer{}
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"remote": {URL: startMockHTTP(t, mock), AllowTools: []string{"echo"}},
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	result, err := mgr.CallTool(t.Context(), "remote", "echo", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "called:echo" {
		t.Fatalf("result = %q, want called:echo", result.Text)
	}
}

func TestManagerRejectsUnknownServer(t *testing.T) {
	mgr := external.NewManager(external.Config{})
	_, err := mgr.ListTools(t.Context(), "missing")
	if !errors.Is(err, external.ErrServerNotFound) {
		t.Fatalf("ListTools error = %v, want unknown server rejected", err)
	}
}

func TestManagerTimesOutSlowServerCall(t *testing.T) {
	mock := &mockHTTPServer{blockTools: true}
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"remote": {URL: startMockHTTP(t, mock)},
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := mgr.ListTools(t.Context(), "remote"); err != nil {
		t.Fatalf("ListTools error = %v, want client initialized before slow call", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := mgr.CallTool(ctx, "remote", "echo", json.RawMessage(`{}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CallTool error = %v, want deadline exceeded", err)
	}
	waitFor(t, "blocked tool call reaching server", func() bool {
		mock.mu.Lock()
		defer mock.mu.Unlock()
		return mock.toolCalls == 1
	})
}

func TestManagerReconnectsAfterStdioServerExit(t *testing.T) {
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"mock": stdioConfig(t, nil),
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := mgr.CallTool(t.Context(), "mock", "crash", json.RawMessage(`{}`)); err == nil {
		t.Fatal("CallTool(crash) error = nil, want server exit to fail the call")
	}
	result, err := mgr.CallTool(t.Context(), "mock", "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("CallTool after server exit error = %v, want reconnect to a fresh server", err)
	}
	if result.Text != `echo:{"text":"hi"}` {
		t.Fatalf("echo result = %q, want echoed arguments", result.Text)
	}
}

func TestManagerBoundsStdioWriteOnTimeout(t *testing.T) {
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"mock": stalledStdioConfig(t),
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := mgr.ListTools(t.Context(), "mock"); err != nil {
		t.Fatalf("ListTools error = %v, want client initialized before stalled call", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	big := json.RawMessage(`{"text":"` + strings.Repeat("a", 1<<20) + `"}`)
	done := make(chan error, 1)
	go func() {
		_, err := mgr.CallTool(ctx, "mock", "echo", big)
		done <- err
	}()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("CallTool error = %v, want deadline exceeded while writing to stalled server", err)
		}
	case <-timer.C:
		t.Fatal("CallTool blocked on stdio write past its context deadline")
	}
}

func TestManagerCloseCancelsHungInitialize(t *testing.T) {
	started := make(chan struct{}, 1)
	mock := &mockHTTPServer{blockInitialize: true, initializeStarted: started}
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"remote": {URL: startMockHTTP(t, mock), Timeout: "10s"},
	}})
	errCh := make(chan error, 1)
	go func() {
		_, err := mgr.ListTools(t.Context(), "remote")
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("server never received initialize request")
	}
	closed := make(chan error, 1)
	go func() {
		closed <- mgr.Close()
	}()
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("Close error = %v, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Close waited on hung initialize instead of cancelling the dial")
	}
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("ListTools error = nil, want cancelled initialize to fail")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("ListTools did not return after Close cancelled the dial")
	}
}

func TestManagerQueuedCallerHonorsContext(t *testing.T) {
	started := make(chan struct{}, 1)
	mock := &mockHTTPServer{blockInitialize: true, initializeStarted: started}
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"remote": {URL: startMockHTTP(t, mock), Timeout: "10s"},
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	first := make(chan error, 1)
	go func() {
		_, err := mgr.ListTools(t.Context(), "remote")
		first <- err
	}()
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("server never received initialize request")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	queued := make(chan error, 1)
	go func() {
		_, err := mgr.ListTools(ctx, "remote")
		queued <- err
	}()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case err := <-queued:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("queued ListTools error = %v, want caller deadline exceeded while dial is in flight", err)
		}
	case <-timer.C:
		t.Fatal("queued ListTools ignored its context deadline while another caller held the dial")
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close error = %v, want nil", err)
	}
	select {
	case err := <-first:
		if err == nil {
			t.Fatal("first ListTools error = nil, want cancelled dial to fail")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("first ListTools did not return after manager close")
	}
}

func TestManagerCancellingOneCallKeepsConcurrentCallWorking(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := listener.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	startedPath := filepath.Join(t.TempDir(), "slow-started")
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"mock": stdioConfig(t, map[string]string{
			"MCP_TEST_SLOW_STARTED": startedPath,
			"MCP_TEST_BLOCK_ADDR":   listener.Addr().String(),
		}),
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := mgr.ListTools(t.Context(), "mock"); err != nil {
		t.Fatal(err)
	}
	slowCtx, cancelSlow := context.WithCancel(t.Context())
	defer cancelSlow()
	slowDone := make(chan error, 1)
	go func() {
		_, err := mgr.CallTool(slowCtx, "mock", "slow", json.RawMessage(`{}`))
		slowDone <- err
	}()
	waitFor(t, "slow tool start", func() bool {
		_, statErr := os.Stat(startedPath)
		return statErr == nil
	})
	blockDone := make(chan struct {
		result mcp.Result
		err    error
	}, 1)
	go func() {
		result, err := mgr.CallTool(t.Context(), "mock", "block", json.RawMessage(`{}`))
		blockDone <- struct {
			result mcp.Result
			err    error
		}{result: result, err: err}
	}()
	if tcpListener, ok := listener.(*net.TCPListener); ok {
		if err := tcpListener.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("accept block connection: %v", err)
	}
	cancelSlow()
	select {
	case err := <-slowDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled CallTool error = %v, want context canceled", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("cancelled CallTool did not return")
	}
	if err := conn.Close(); err != nil {
		t.Error(err)
	}
	select {
	case got := <-blockDone:
		if got.err != nil {
			t.Fatalf("concurrent CallTool error = %v, want the connection to stay open", got.err)
		}
		if got.result.Text != "released" {
			t.Fatalf("concurrent CallTool result = %q, want released", got.result.Text)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("concurrent CallTool did not return")
	}
}

func TestManagerCloseKillsStdioServerProcessTree(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "grandchild.pid")
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"mock": stdioConfig(t, map[string]string{"GO_WANT_EXTERNAL_MCP_SPAWN_GRANDCHILD": pidPath}),
	}})
	pid := 0
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
		killIfAlive(t, pid)
	})
	if _, err := mgr.ListTools(t.Context(), "mock"); err != nil {
		t.Fatal(err)
	}
	pid = readGrandchildPID(t, pidPath)
	if !process.Alive(pid) {
		t.Fatalf("grandchild %d exited before Close", pid)
	}
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "grandchild exit", func() bool {
		return !process.Alive(pid)
	})
}

func TestManagerKillsGrandchildWhenStdioServerCrashes(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "grandchild.pid")
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"mock": stdioConfig(t, map[string]string{"GO_WANT_EXTERNAL_MCP_SPAWN_GRANDCHILD": pidPath}),
	}})
	pid := 0
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
		killIfAlive(t, pid)
	})
	if _, err := mgr.ListTools(t.Context(), "mock"); err != nil {
		t.Fatal(err)
	}
	pid = readGrandchildPID(t, pidPath)
	if !process.Alive(pid) {
		t.Fatalf("grandchild %d exited before the server crash", pid)
	}
	if _, err := mgr.CallTool(t.Context(), "mock", "crash", json.RawMessage(`{}`)); err == nil {
		t.Fatal("CallTool(crash) error = nil, want the server exit to fail the call")
	}
	waitFor(t, "grandchild exit after server crash", func() bool {
		return !process.Alive(pid)
	})
}

func readGrandchildPID(t *testing.T, path string) int {
	t.Helper()
	var pid int
	waitFor(t, "grandchild pid file", func() bool {
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return false
		}
		parsed, parseErr := strconv.Atoi(strings.TrimSpace(string(raw)))
		if parseErr != nil {
			return false
		}
		pid = parsed
		return true
	})
	return pid
}

func killIfAlive(t *testing.T, pid int) {
	t.Helper()
	if pid <= 0 || !process.Alive(pid) {
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Error(err)
		return
	}
	if err := proc.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Error(err)
	}
}

func TestHelperProcess(t *testing.T) {
	if pidPath := os.Getenv("GO_WANT_EXTERNAL_MCP_GRANDCHILD_PID"); pidPath != "" {
		if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		time.Sleep(time.Hour)
		os.Exit(0)
	}
	if os.Getenv("GO_WANT_EXTERNAL_MCP_HELPER") != "1" {
		return
	}
	if os.Getenv("GO_WANT_EXTERNAL_MCP_STALL_STDIN") == "1" {
		serveStalledMCP()
		os.Exit(0)
	}
	if spawnPath := os.Getenv("GO_WANT_EXTERNAL_MCP_SPAWN_GRANDCHILD"); spawnPath != "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		child := exec.Command(exe, "-test.run=^TestHelperProcess$")
		child.Env = append(os.Environ(), "GO_WANT_EXTERNAL_MCP_GRANDCHILD_PID="+spawnPath)
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if err := mcp.Serve(context.Background(), os.Stdin, os.Stdout, helperHandler{}, mcp.ServerInfo{Name: "mock", Version: "1"}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

type helperHandler struct{}

func serveStalledMCP() {
	reader := bufio.NewReader(os.Stdin)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if len(msg.ID) == 0 || string(msg.ID) == "null" {
			continue
		}
		switch msg.Method {
		case mcp.MethodInitialize:
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{},"serverInfo":{"name":"mock","version":"1"}}}`+"\n", msg.ID, mcp.LatestProtocolVersion)
		case mcp.MethodToolsList:
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"echo","description":"Echo","inputSchema":{"type":"object"}}]}}`+"\n", msg.ID)
			time.Sleep(time.Hour)
			return
		}
	}
}

func (helperHandler) Tools() []mcp.Tool {
	return []mcp.Tool{
		{Name: "echo", Description: "Echo arguments", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "readonly_info", Description: "Read only info", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "env", Description: "Read an env value", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "crash", Description: "Exit the server", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "slow", Description: "Block until cancelled", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "block", Description: "Block until the peer closes", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
}

func (helperHandler) ReadOnly(name string) bool {
	return name == "readonly_info"
}

func (helperHandler) Parallel(name string) bool {
	return name == "slow" || name == "block"
}

func (helperHandler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	switch name {
	case "echo":
		return mcp.Result{Text: "echo:" + string(args)}, nil
	case "readonly_info":
		return mcp.Result{Text: "read only"}, nil
	case "env":
		return mcp.Result{Text: os.Getenv("MCP_TEST_VALUE")}, nil
	case "crash":
		os.Exit(1)
		return mcp.Result{}, nil
	case "slow":
		if path := os.Getenv("MCP_TEST_SLOW_STARTED"); path != "" {
			if err := os.WriteFile(path, []byte("started"), 0o600); err != nil {
				return mcp.Result{}, err
			}
		}
		<-ctx.Done()
		return mcp.Result{}, ctx.Err()
	case "block":
		conn, err := net.Dial("tcp", os.Getenv("MCP_TEST_BLOCK_ADDR"))
		if err != nil {
			return mcp.Result{}, err
		}
		defer func() {
			if closeErr := conn.Close(); closeErr != nil {
				return
			}
		}()
		if _, err := io.Copy(io.Discard, conn); err != nil {
			return mcp.Result{}, err
		}
		return mcp.Result{Text: "released"}, nil
	default:
		return mcp.Result{}, fmt.Errorf("unknown tool %q", name)
	}
}

func stdioConfig(t *testing.T, extra map[string]string) external.ServerConfig {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"GO_WANT_EXTERNAL_MCP_HELPER": "1"}
	for key, value := range extra {
		env[key] = value
	}
	return external.ServerConfig{
		Command: exe,
		Args:    []string{"-test.run=^TestHelperProcess$"},
		Env:     env,
	}
}

func stalledStdioConfig(t *testing.T) external.ServerConfig {
	t.Helper()
	cfg := stdioConfig(t, map[string]string{"GO_WANT_EXTERNAL_MCP_STALL_STDIN": "1"})
	return cfg
}

type mockHTTPServer struct {
	mu                sync.Mutex
	apiKey            string
	sessionID         string
	deleteSession     string
	toolCalls         int
	blockTools        bool
	blockInitialize   bool
	initializeStarted chan struct{}
	tools             []mcp.Tool
}

func startMockHTTP(t *testing.T, mock *mockHTTPServer) string {
	t.Helper()
	server := httptest.NewServer(mock.handler(t))
	t.Cleanup(server.Close)
	return server.URL
}

func (m *mockHTTPServer) handler(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.apiKey != "" && r.Header.Get("X-API-Key") != m.apiKey {
			t.Errorf("X-API-Key = %q, want %q", r.Header.Get("X-API-Key"), m.apiKey)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			m.mu.Lock()
			m.deleteSession = r.Header.Get("Mcp-Session-Id")
			m.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var envelope struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Errorf("decode request body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(envelope.ID) == 0 || string(envelope.ID) == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if m.sessionID != "" {
			w.Header().Set("Mcp-Session-Id", m.sessionID)
		}
		switch envelope.Method {
		case mcp.MethodInitialize:
			if m.initializeStarted != nil {
				select {
				case m.initializeStarted <- struct{}{}:
				default:
				}
			}
			if m.blockInitialize {
				<-r.Context().Done()
				return
			}
			writeMockInitialize(t, w, envelope.ID)
		case mcp.MethodToolsList:
			tools := m.tools
			if tools == nil {
				tools = []mcp.Tool{{
					Name:        "echo",
					Description: "Echo",
					InputSchema: json.RawMessage(`{"type":"object"}`),
					Annotations: mcp.Annotations{ReadOnly: true},
				}}
			}
			writeMockTools(t, w, envelope.ID, tools)
		case mcp.MethodToolsCall:
			var params struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(envelope.Params, &params); err != nil {
				t.Errorf("decode call params: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			m.toolCalls++
			m.mu.Unlock()
			if m.blockTools {
				<-r.Context().Done()
				return
			}
			writeMockCall(t, w, envelope.ID, "called:"+params.Name)
		default:
			writeMockError(t, w, envelope.ID, mcp.CodeMethodNotFound, "unknown method "+envelope.Method)
		}
	})
}

type mockInitializeResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    struct{}       `json:"capabilities"`
	ServerInfo      mcp.ServerInfo `json:"serverInfo"`
}

type mockToolsListResult struct {
	Tools []mcp.Tool `json:"tools"`
}

type mockContent struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type mockCallResult struct {
	Content []mockContent `json:"content"`
}

func writeMockInitialize(t *testing.T, w http.ResponseWriter, id json.RawMessage) {
	t.Helper()
	raw, err := json.Marshal(mockInitializeResult{
		ProtocolVersion: mcp.LatestProtocolVersion,
		Capabilities:    struct{}{},
		ServerInfo:      mcp.ServerInfo{Name: "mock", Version: "1"},
	})
	if err != nil {
		t.Errorf("marshal initialize result: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	writeMockEnvelope(t, w, id, raw)
}

func writeMockTools(t *testing.T, w http.ResponseWriter, id json.RawMessage, tools []mcp.Tool) {
	t.Helper()
	raw, err := json.Marshal(mockToolsListResult{Tools: tools})
	if err != nil {
		t.Errorf("marshal tools result: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	writeMockEnvelope(t, w, id, raw)
}

func writeMockCall(t *testing.T, w http.ResponseWriter, id json.RawMessage, text string) {
	t.Helper()
	raw, err := json.Marshal(mockCallResult{Content: []mockContent{{Type: "text", Text: text}}})
	if err != nil {
		t.Errorf("marshal call result: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	writeMockEnvelope(t, w, id, raw)
}

func writeMockEnvelope(t *testing.T, w http.ResponseWriter, id, result json.RawMessage) {
	t.Helper()
	body, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
	}{JSONRPC: "2.0", ID: id, Result: result})
	if err != nil {
		t.Errorf("marshal envelope: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(body); err != nil {
		t.Errorf("write response: %v", err)
	}
}

func writeMockError(t *testing.T, w http.ResponseWriter, id json.RawMessage, code int, message string) {
	t.Helper()
	body, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   *mcp.Error      `json:"error"`
	}{JSONRPC: "2.0", ID: id, Error: &mcp.Error{Code: code, Message: message}})
	if err != nil {
		t.Errorf("marshal error envelope: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(body); err != nil {
		t.Errorf("write response: %v", err)
	}
}

func writeConfigFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ok() {
			return
		}
		select {
		case <-deadline.Done():
			t.Fatalf("timed out waiting for %s", what)
		case <-ticker.C:
		}
	}
}
