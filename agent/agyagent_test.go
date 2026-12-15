package agent_test

import (
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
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
