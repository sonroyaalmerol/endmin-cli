package testkit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

const (
	bridgeServerName = "workflow"
	bridgeSocketArg  = "--socket"
	bridgeTokenEnv   = "ENDMIN_BRIDGE_TOKEN"

	researchMarker = "Endmin Research ("
)

func Close(t *testing.T, conns ...*acp.Conn) {
	t.Helper()
	for _, conn := range conns {
		if err := conn.Close(); err != nil {
			t.Errorf("close connection: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()
	for _, conn := range conns {
		if err := conn.Wait(ctx); err != nil {
			t.Errorf("wait for connection: %v", err)
		}
	}
}

func GitRepo(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	InitGit(t, dir)
	return dir
}

// InitGit makes dir a Git repository with an empty commit.
func InitGit(t testing.TB, dir string) {
	t.Helper()
	RequireGit(t)
	git(t, dir, "init", "-q")
	git(t, dir, "-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "init")
}

// quietGit keeps a commit from starting git's maintenance in the background,
// which goes on changing .git while a test compares it.
func quietGit() []string {
	return []string{"-c", "maintenance.auto=false", "-c", "gc.auto=0"}
}

func git(t testing.TB, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append(quietGit(), args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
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

func PromptText(p acp.PromptParams) string {
	var parts []string
	for _, block := range p.Prompt {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func PromptTexts(prompts []acp.PromptParams) []string {
	out := make([]string, 0, len(prompts))
	for _, prompt := range prompts {
		out = append(out, PromptText(prompt))
	}
	return out
}

func WaitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if cond() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-ticker.C:
		}
	}
}

func WaitEvent[T any](t *testing.T, events <-chan T, timeout time.Duration, what string, label func(T) string, match func(T) bool) T {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var seen []string
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatalf("event stream closed while waiting for %s; seen %v", what, seen)
			}
			seen = append(seen, label(event))
			if match(event) {
				return event
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s; seen %v", what, seen)
		}
	}
}

type Errors struct {
	mu     sync.Mutex
	errors []error
}

func (e *Errors) Add(err error) {
	if err == nil {
		return
	}
	e.mu.Lock()
	e.errors = append(e.errors, err)
	e.mu.Unlock()
}

func (e *Errors) First() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.errors) == 0 {
		return nil
	}
	return e.errors[0]
}

func ProbeScript(delay time.Duration, toolCallID string, starter *ACPHost) (Script, *Errors) {
	errs := &Errors{}
	script := Script{
		Delay: delay,
		Permission: &acp.PermissionRequest{
			ToolCall: acp.ToolCallUpdate{ToolCallID: toolCallID, Name: "custom_tool", Kind: acp.ToolKindOther},
		},
	}
	script.PromptHook = func(ctx context.Context, prompt acp.PromptParams) {
		if !strings.Contains(PromptText(prompt), researchMarker) {
			return
		}
		fake := starter.Fake()
		if fake == nil {
			return
		}
		path, token, ok := BridgeFrom(fake.NewSessions())
		if !ok {
			return
		}
		result, err := CallBridge(ctx, path, token, "workflow_control", map[string]any{"stage": "execute", "brief": "permission probe"})
		if err != nil {
			errs.Add(err)
			return
		}
		if result.IsError {
			errs.Add(fmt.Errorf("bridge: %s", result.Text))
		}
	}
	return script, errs
}

type NopWriteCloser struct{}

func (NopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }

func (NopWriteCloser) Close() error { return nil }

// WriteAgyStub writes an agy executable that exits cleanly into a new temp dir
// and returns the dir, for tests that only need agy to be resolvable.
func WriteAgyStub(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	name, body := "agy", "#!/bin/sh\nexit 0\n"
	if runtime.GOOS == "windows" {
		name, body = "agy.cmd", "@exit /b 0\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatalf("write stub agy: %v", err)
	}
	return dir
}

// RunWithoutAgy runs a package's tests with an agy that only fails in front of
// the real one, which would use the developer's account and fill its folders.
func RunWithoutAgy(m *testing.M) int {
	dir, err := os.MkdirTemp("", "endmin-no-agy-")
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			panic(err)
		}
	}()
	name, body := "agy", "#!/bin/sh\nexit 1\n"
	if runtime.GOOS == "windows" {
		name, body = "agy.cmd", "@exit /b 1\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		panic(err)
	}
	if err := os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		panic(err)
	}
	return m.Run()
}

// RequireGit skips the test when git is not on PATH.
func RequireGit(t testing.TB) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
}
