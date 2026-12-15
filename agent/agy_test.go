package agent_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func testSpec() agent.AgyAgentSpec {
	return agent.AgyAgentSpec{
		Name:        agent.AgyAgentName,
		Description: "Endmin harness driver.",
		Server:      "workflow",
		Tools:       []string{"workflow_read", "workflow_bash", "read"},
		Body:        "Only the mcp_workflow_* tools are available.",
	}
}

func TestRenderGolden(t *testing.T) {
	got, err := agent.RenderAgyAgent(testSpec())
	if err != nil {
		t.Fatal(err)
	}
	want := `---
name: endmin
description: "Endmin harness driver."
mainAgent: true
subagent: false
tools: []
skills: []
inheritCustomizations: false
mcpServers:
  - name: workflow
    tools:
      read: {eager: true}
      workflow_bash: {eager: true}
      workflow_read: {eager: true}
---
# endmin

Only the mcp_workflow_* tools are available.
`
	if string(got) != want {
		t.Fatalf("render =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderRejectsInvalidSpecs(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*agent.AgyAgentSpec)
	}{
		{"empty name", func(s *agent.AgyAgentSpec) { s.Name = "" }},
		{"name with space", func(s *agent.AgyAgentSpec) { s.Name = "endmin cli" }},
		{"server with slash", func(s *agent.AgyAgentSpec) { s.Server = "workflow/tools" }},
		{"empty tool", func(s *agent.AgyAgentSpec) { s.Tools = []string{""} }},
		{"tool with colon", func(s *agent.AgyAgentSpec) { s.Tools = []string{"workflow:read"} }},
		{"empty description", func(s *agent.AgyAgentSpec) { s.Description = "  " }},
		{"multiline description", func(s *agent.AgyAgentSpec) { s.Description = "two\nlines" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := testSpec()
			tt.mutate(&spec)
			if _, err := agent.RenderAgyAgent(spec); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestRenderDeduplicatesTools(t *testing.T) {
	spec := testSpec()
	spec.Tools = []string{"read", "read", "bash"}
	out, err := agent.RenderAgyAgent(spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(out), "read: {eager: true}") != 1 {
		t.Fatalf("render =\n%s", out)
	}
}

func TestInstallWritesAgentAndLinksAppData(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	target := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	profile, err := agent.InstallAgyAgent(agentDir, home, testSpec(), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	wantAgent := filepath.Join(agentDir, "agy", "gemini", "config", "agents", "endmin", "agent.md")
	if profile.AgentFile != wantAgent {
		t.Fatalf("agent file = %q, want %q", profile.AgentFile, wantAgent)
	}
	if profile.GeminiDir != filepath.Join(agentDir, "agy", "gemini") {
		t.Fatalf("gemini dir = %q", profile.GeminiDir)
	}
	if profile.LogFile != filepath.Join(agentDir, "agy", "logs", "acp-run-1.log") {
		t.Fatalf("log file = %q", profile.LogFile)
	}
	if len(profile.Warnings) != 0 {
		t.Fatalf("warnings = %v", profile.Warnings)
	}
	rendered, err := agent.RenderAgyAgent(testSpec())
	if err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(profile.AgentFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(installed) != string(rendered) {
		t.Fatalf("installed =\n%s\nwant\n%s", installed, rendered)
	}
	info, err := os.Stat(profile.AgentFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("agent file mode = %v", info.Mode().Perm())
	}
	info, err = os.Stat(filepath.Dir(profile.AgentFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 && runtime.GOOS != "windows" {
		t.Fatalf("agent dir mode = %v", info.Mode().Perm())
	}
	link := filepath.Join(profile.GeminiDir, "antigravity-cli")
	current, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if current != target {
		t.Fatalf("symlink = %q, want %q", current, target)
	}
}

func TestInstallReplacesStaleSymlink(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	target := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(agentDir, "agy", "gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "elsewhere"), link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	profile, err := agent.InstallAgyAgent(agentDir, home, testSpec(), "run-2")
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.Readlink(filepath.Join(profile.GeminiDir, "antigravity-cli"))
	if err != nil {
		t.Fatal(err)
	}
	if current != target {
		t.Fatalf("symlink = %q, want %q", current, target)
	}
}

func TestInstallRejectsRealPath(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	link := filepath.Join(agentDir, "agy", "gemini", "antigravity-cli")
	if err := os.MkdirAll(link, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.InstallAgyAgent(agentDir, home, testSpec(), "run-3"); err == nil {
		t.Fatal("expected an error")
	}
}

func TestInstallAllowsDanglingSymlink(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	profile, err := agent.InstallAgyAgent(agentDir, home, testSpec(), "run-4")
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Warnings) != 1 || !strings.Contains(profile.Warnings[0], "antigravity-cli") {
		t.Fatalf("warnings = %v", profile.Warnings)
	}
}

func TestInstallRejectsInvalidRunID(t *testing.T) {
	if _, err := agent.InstallAgyAgent(t.TempDir(), t.TempDir(), testSpec(), "../escape"); err == nil {
		t.Fatal("expected an error")
	}
}

func TestInstallConcurrent(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	const agents = 16
	profiles := make([]agent.AgyProfile, agents)
	errs := make([]error, agents)
	var wg sync.WaitGroup
	for i := range agents {
		wg.Go(func() {
			profiles[i], errs[i] = agent.InstallAgyAgent(agentDir, home, testSpec(), fmt.Sprintf("run-%d", i))
		})
	}
	wg.Wait()
	logFiles := make(map[string]bool, agents)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("install run-%d: %v", i, err)
		}
		wantLog := filepath.Join(agentDir, "agy", "logs", fmt.Sprintf("acp-run-%d.log", i))
		if profiles[i].LogFile != wantLog {
			t.Fatalf("install run-%d log file = %q, want %q", i, profiles[i].LogFile, wantLog)
		}
		if logFiles[profiles[i].LogFile] {
			t.Fatalf("install run-%d reused log file %q", i, profiles[i].LogFile)
		}
		logFiles[profiles[i].LogFile] = true
	}
	wantAgent := filepath.Join(agentDir, "agy", "gemini", "config", "agents", "endmin", "agent.md")
	rendered, err := agent.RenderAgyAgent(testSpec())
	if err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(wantAgent)
	if err != nil {
		t.Fatal(err)
	}
	if string(installed) != string(rendered) {
		t.Fatalf("installed =\n%s\nwant\n%s", installed, rendered)
	}
	link := filepath.Join(agentDir, "agy", "gemini", "antigravity-cli")
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("app data link: %v", err)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "agy", "install.lock")); err != nil {
		t.Fatalf("install lock: %v", err)
	}
}

func TestProfileArgs(t *testing.T) {
	profile := agent.AgyProfile{
		Name:      agent.AgyAgentName,
		GeminiDir: "/tmp/agent/gemini",
		LogFile:   "/tmp/agent/logs/acp-run.log",
	}
	got := strings.Join(profile.Args(), " ")
	want := "--agent endmin --gemini-dir /tmp/agent/gemini --log-file /tmp/agent/logs/acp-run.log"
	if got != want {
		t.Fatalf("args = %q, want %q", got, want)
	}
	if args := (agent.AgyProfile{}).Args(); len(args) != 0 {
		t.Fatalf("empty profile args = %v", args)
	}
}

func TestFallbackSince(t *testing.T) {
	const line = "some log\nAgent \"endmin\" not found, falling back to default\nmore\n"
	dir := t.TempDir()
	logFile := filepath.Join(dir, "acp.log")
	if err := os.WriteFile(logFile, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	fell, next, err := agent.AgyFallbackSince(logFile, agent.AgyAgentName, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !fell {
		t.Fatal("fallback not detected")
	}
	if next != int64(len(line)) {
		t.Fatalf("next = %d, want %d", next, len(line))
	}
	if err := os.WriteFile(logFile, []byte("Agent \"other\" not found, falling back to default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fell, _, err = agent.AgyFallbackSince(logFile, agent.AgyAgentName, 0)
	if err != nil {
		t.Fatal(err)
	}
	if fell {
		t.Fatal("unexpected fallback")
	}
}

func TestFallbackSinceHonoursOffset(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "acp.log")
	first := "Agent \"endmin\" not found, falling back to default\n"
	if err := os.WriteFile(logFile, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	offset := int64(len(first))
	if _, next, err := agent.AgyFallbackSince(logFile, agent.AgyAgentName, 0); err != nil || next != offset {
		t.Fatalf("next = %d, err = %v", next, err)
	}
	fell, next, err := agent.AgyFallbackSince(logFile, agent.AgyAgentName, offset)
	if err != nil {
		t.Fatal(err)
	}
	if fell {
		t.Fatal("offset did not skip the earlier match")
	}
	if next != offset {
		t.Fatalf("next = %d, want %d", next, offset)
	}
	file, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(first); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	fell, next, err = agent.AgyFallbackSince(logFile, agent.AgyAgentName, offset)
	if err != nil {
		t.Fatal(err)
	}
	if !fell {
		t.Fatal("appended fallback not detected")
	}
	if next != 2*offset {
		t.Fatalf("next = %d, want %d", next, 2*offset)
	}
}

func TestFallbackSinceMissingFile(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "missing.log")
	fell, next, err := agent.AgyFallbackSince(logFile, agent.AgyAgentName, 7)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v", err)
	}
	if fell || next != 7 {
		t.Fatalf("fell = %v, next = %d", fell, next)
	}
}

const (
	// backendACPHelperEnv marks the re-exec child so the helper test speaks ACP
	// over its real stdin/stdout instead of running assertions.
	backendACPHelperEnv = "BACKEND_ACP_SUBPROCESS_HELPER"
	// backendACPModeEnv selects a helper mode: "" speaks ACP, "fail" exits 1 so
	// the model probe is exercised against an agent that cannot start.
	backendACPModeEnv = "BACKEND_ACP_MODE"
	// backendACPProbeLogEnv names a file the helper appends one line to per
	// spawn, which lets a test prove the model cache avoided a second process.
	backendACPProbeLogEnv = "BACKEND_ACP_SPAWN_LOG"
	// backendACPPermPathEnv asks the helper to demand permission for a path
	// before answering the prompt, which exercises the worker policies.
	backendACPPermPathEnv = "BACKEND_ACP_PERM_PATH"

	backendACPSessionID    = "sub-backend-1"
	backendACPPermissionID = 9001
)

// TestBackendACPSubprocessHelper is a re-exec helper. The parent tests spawn the
// test binary again with backendACPHelperEnv set, so this function speaks
// newline-delimited JSON-RPC 2.0 as an ACP agent over stdin/stdout. It always
// exits explicitly so the test framework never prints PASS onto the wire.
func TestBackendACPSubprocessHelper(t *testing.T) {
	if os.Getenv(backendACPHelperEnv) != "1" {
		return
	}
	if os.Getenv(backendACPModeEnv) == "fail" {
		os.Exit(1)
	}
	code := 0
	if err := runBackendACPHelper(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "backend acp subprocess helper: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

// runBackendACPHelper answers the small slice of the Agent Client Protocol the
// backend uses: initialize, session/new, session/set_model, session/prompt and
// session/cancel. It returns nil on stdin EOF so the parent's Close ends the
// child cleanly.
func runBackendACPHelper(in io.Reader, out io.Writer) error {
	if err := recordBackendACPProbe(os.Getenv(backendACPProbeLogEnv)); err != nil {
		return err
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	encoder := json.NewEncoder(out)
	permPath := os.Getenv(backendACPPermPathEnv)
	chosenModel := "alpha"
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ModelID string `json:"modelId"`
			} `json:"params"`
		}
		if err := json.Unmarshal(line, &request); err != nil {
			return fmt.Errorf("decode request: %w", err)
		}
		switch request.Method {
		case acp.MethodInitialize:
			if err := writeBackendACPMessage(encoder, request.ID, map[string]any{
				"protocolVersion":   1,
				"agentCapabilities": map[string]any{},
				"agentInfo": map[string]any{
					"name":    "backend-helper",
					"version": "1.0",
				},
			}); err != nil {
				return err
			}
		case acp.MethodSessionNew:
			if err := writeBackendACPMessage(encoder, request.ID, map[string]any{
				"sessionId": backendACPSessionID,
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
			chosenModel = request.Params.ModelID
			if err := writeBackendACPMessage(encoder, request.ID, map[string]any{}); err != nil {
				return err
			}
		case acp.MethodSessionPrompt:
			text := fmt.Sprintf("model=%s", chosenModel)
			if permPath != "" {
				outcome, optionID, err := askBackendACPPermission(scanner, encoder, permPath)
				if err != nil {
					return err
				}
				text = fmt.Sprintf("%s perm=%s:%s", text, outcome, optionID)
			}
			if err := writeBackendACPNotification(encoder, acp.MethodSessionUpdate, map[string]any{
				"sessionId": backendACPSessionID,
				"update": map[string]any{
					"sessionUpdate": acp.UpdateAgentMessageChunk,
					"content":       map[string]any{"type": "text", "text": text},
				},
			}); err != nil {
				return err
			}
			if err := writeBackendACPMessage(encoder, request.ID, map[string]any{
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
			if err := encoder.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      request.ID,
				"error": map[string]any{
					"code":    -32601,
					"message": "method not found: " + request.Method,
				},
			}); err != nil {
				return fmt.Errorf("encode error response: %w", err)
			}
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read stdin: %w", err)
	}
	return nil
}

// askBackendACPPermission sends a session/request_permission request for an edit
// and blocks until the client answers it with the matching JSON-RPC id, so the
// worker's policy decision becomes visible in the assistant text.
func askBackendACPPermission(scanner *bufio.Scanner, encoder *json.Encoder, path string) (string, string, error) {
	envelope := map[string]any{
		"jsonrpc": "2.0",
		"id":      backendACPPermissionID,
		"method":  acp.MethodRequestPermission,
		"params": map[string]any{
			"sessionId": backendACPSessionID,
			"toolCall": map[string]any{
				"toolCallId": "tc-1",
				"title":      "edit file",
				"kind":       acp.ToolKindEdit,
				"locations":  []map[string]any{{"path": path}},
			},
			"options": []map[string]any{
				{"optionId": "allow", "name": "Allow", "kind": acp.PermissionAllowOnce},
				{"optionId": "reject", "name": "Reject", "kind": acp.PermissionRejectOnce},
			},
		},
	}
	if err := encoder.Encode(envelope); err != nil {
		return "", "", fmt.Errorf("encode permission request: %w", err)
	}
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var response struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(line, &response); err != nil {
			return "", "", fmt.Errorf("decode permission response: %w", err)
		}
		if response.ID == nil || *response.ID != backendACPPermissionID {
			continue
		}
		if len(response.Error) > 0 && string(response.Error) != "null" {
			return "", "", fmt.Errorf("permission request failed: %s", response.Error)
		}
		var result struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		if err := json.Unmarshal(response.Result, &result); err != nil {
			return "", "", fmt.Errorf("decode permission outcome: %w", err)
		}
		return result.Outcome.Outcome, result.Outcome.OptionID, nil
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return "", "", fmt.Errorf("read permission response: %w", err)
	}
	return "", "", errors.New("stdin closed while waiting for the permission answer")
}

// recordBackendACPProbe appends one line per spawned helper so a test can count
// how many processes the backend started.
func recordBackendACPProbe(path string) error {
	if path == "" {
		return nil
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open spawn log: %w", err)
	}
	if _, err := file.WriteString("spawn\n"); err != nil {
		return errors.Join(fmt.Errorf("write spawn log: %w", err), file.Close())
	}
	return file.Close()
}

// writeBackendACPMessage answers a request with a successful result.
func writeBackendACPMessage(encoder *json.Encoder, id json.RawMessage, result any) error {
	if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result}); err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	return nil
}

// writeBackendACPNotification sends a notification that expects no response.
func writeBackendACPNotification(encoder *json.Encoder, method string, params any) error {
	if err := encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": method, "params": params}); err != nil {
		return fmt.Errorf("encode notification: %w", err)
	}
	return nil
}

// helperBinary is the absolute path of this test binary, which the helper tests
// re-exec as an ACP agent. An absolute path keeps the child runnable even when
// the backend starts it in another working directory.
func helperBinary(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatalf("resolve the test binary: %v", err)
	}
	return path
}

// helperEnv is the parent environment with the helper overrides applied last, so
// the child keeps the ambient environment (PATH, GORACE, ...) without duplicate
// keys.
func helperEnv(extra ...string) []string {
	overridden := make(map[string]bool, len(extra))
	for _, entry := range extra {
		if key, _, ok := strings.Cut(entry, "="); ok {
			overridden[key] = true
		}
	}
	env := make([]string, 0, len(os.Environ())+len(extra))
	for _, entry := range os.Environ() {
		if key, _, ok := strings.Cut(entry, "="); ok && overridden[key] {
			continue
		}
		env = append(env, entry)
	}
	return append(env, extra...)
}

// subprocessProvider is the acp provider every subprocess test starts: this test
// binary re-executed as the helper.
func subprocessProvider(t *testing.T, extra ...string) specpkg.Provider {
	t.Helper()
	return specpkg.Provider{
		Kind:    specpkg.ProviderKindACP,
		Command: helperBinary(t),
		Args:    []string{"-test.run=^TestBackendACPSubprocessHelper$"},
		Env:     helperEnv(append([]string{backendACPHelperEnv + "=1"}, extra...)...),
	}
}

// subprocessBackend builds a registry whose one provider is "sub". The registry
// keeps Starter nil so the acp backend really spawns the helper over OS pipes.
func subprocessBackend(t *testing.T, provider specpkg.Provider) agent.Backend {
	t.Helper()
	registry := agent.NewBackendRegistry(agent.BackendDeps{
		Config: specpkg.ModelConfig{Providers: map[string]specpkg.Provider{"sub": provider}},
	})
	b, ok := registry.Backend("sub")
	if !ok {
		t.Fatal("Backend(sub) is missing")
	}
	return b
}

// spawnCount counts the helper spawns recorded in a probe log.
func spawnCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read spawn log: %v", err)
	}
	return bytes.Count(data, []byte("spawn\n"))
}

func TestACPBackendSubprocessModelsProbeAndCache(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	logPath := filepath.Join(t.TempDir(), "spawn.log")
	b := subprocessBackend(t, subprocessProvider(t, backendACPProbeLogEnv+"="+logPath))

	first, err := b.Models(ctx)
	if err != nil {
		t.Fatalf("Models err = %v", err)
	}
	if got := modelKeys(first); !slices.Equal(got, []string{"sub/alpha", "sub/beta"}) {
		t.Fatalf("Models = %v, want [sub/alpha sub/beta]", got)
	}
	second, err := b.Models(ctx)
	if err != nil {
		t.Fatalf("second Models err = %v", err)
	}
	if got := modelKeys(second); !slices.Equal(got, []string{"sub/alpha", "sub/beta"}) {
		t.Fatalf("second Models = %v, want the cached [sub/alpha sub/beta]", got)
	}
	if got := spawnCount(t, logPath); got != 1 {
		t.Fatalf("helper spawns = %d, want 1 (the second listing must use the cache)", got)
	}
}

func TestACPBackendSubprocessModelsProbeFailureFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	b := subprocessBackend(t, subprocessProvider(t, backendACPModeEnv+"=fail"))
	models, err := b.Models(ctx)
	if err != nil {
		t.Fatalf("Models err = %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("Models = %v, want the single default model", modelKeys(models))
	}
	if models[0].Provider != "sub" || models[0].ID != "default" {
		t.Fatalf("fallback model = %+v, want sub/default", models[0])
	}
}

func TestACPBackendSubprocessPrepareRuntime(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	provider := subprocessProvider(t)
	b := subprocessBackend(t, provider)
	spec, err := b.PrepareRuntime(ctx, agent.RuntimeEnv{})
	if err != nil {
		t.Fatalf("PrepareRuntime err = %v", err)
	}
	if spec.Key != "acp:sub" {
		t.Errorf("runtime key = %q, want acp:sub", spec.Key)
	}
	if !spec.RawArgs {
		t.Error("runtime spec must pass the provider argv through verbatim")
	}
	if spec.Starter != nil {
		t.Errorf("runtime starter = %v, want nil so the real exec starter spawns the agent", spec.Starter)
	}
	if spec.Path != provider.Command {
		t.Errorf("runtime path = %q, want %q", spec.Path, provider.Command)
	}
	if !slices.Equal(spec.Args, provider.Args) {
		t.Errorf("runtime args = %v, want %v", spec.Args, provider.Args)
	}
	if !slices.Equal(spec.Env, provider.Env) {
		t.Errorf("runtime env was not preserved: %v, want %v", spec.Env, provider.Env)
	}
	if spec.ProviderName != "sub" {
		t.Errorf("runtime provider name = %q, want sub", spec.ProviderName)
	}
}

func TestACPBackendSubprocessExecuteWorker(t *testing.T) {
	workDir := t.TempDir()
	outsideDir := t.TempDir()
	insidePath := filepath.Join(workDir, "ok.txt")
	outsidePath := filepath.Join(outsideDir, "nope.txt")
	for _, path := range []string{insidePath, outsidePath} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", path, err)
		}
	}

	tests := []struct {
		name     string
		readOnly bool
		permPath string
		want     []string
	}{
		{
			name:     "allowed_in_workspace",
			permPath: insidePath,
			want:     []string{"model=beta", "perm=selected:allow"},
		},
		{
			name:     "rejected_outside_workspace",
			permPath: outsidePath,
			want:     []string{"perm=selected:reject"},
		},
		{
			name:     "rejected_when_readonly",
			readOnly: true,
			permPath: insidePath,
			want:     []string{"perm=selected:reject"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The whole turn, including the child's teardown, is bounded so a
			// wedged helper can never hang the suite.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			b := subprocessBackend(t, subprocessProvider(t, backendACPPermPathEnv+"="+tc.permPath))
			result, err := b.ExecuteWorker(ctx, agent.WorkerRequest{
				Model:    "beta",
				Prompt:   "edit the file",
				Cwd:      workDir,
				Env:      []string{backendACPPermPathEnv + "=" + tc.permPath},
				ReadOnly: tc.readOnly,
				Timeout:  time.Minute,
			})
			if err != nil {
				t.Fatalf("ExecuteWorker err = %v", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(result.Text, want) {
					t.Fatalf("worker text = %q, want it to contain %q", result.Text, want)
				}
			}
			if result.Model != "sub/beta" {
				t.Errorf("worker model = %q, want sub/beta", result.Model)
			}
			// A worker turn must not leave the agent process running: the session
			// is closed before ExecuteWorker returns, so a second turn spawns a
			// fresh helper and still succeeds.
			second, err := b.ExecuteWorker(ctx, agent.WorkerRequest{
				Model:   "beta",
				Prompt:  "again",
				Cwd:     workDir,
				Env:     []string{backendACPPermPathEnv + "=" + tc.permPath},
				Timeout: time.Minute,
			})
			if err != nil {
				t.Fatalf("second ExecuteWorker err = %v", err)
			}
			if !strings.Contains(second.Text, "model=beta") {
				t.Fatalf("second worker text = %q", second.Text)
			}
		})
	}
}
