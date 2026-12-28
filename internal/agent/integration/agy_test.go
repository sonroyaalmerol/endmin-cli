package integration_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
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

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func testSpec() agent.AgyAgentSpec {
	return agent.AgyAgentSpec{
		Name:        agent.AgyAgentName,
		Description: "Endmin harness driver.",
		Server:      "workflow",
		Tools:       []string{"workflow_read", "workflow_bash", "read"},
		Body:        prompt.Content("Only the mcp_workflow_* tools are available."),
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
excludeDefaultComponents: true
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
	spec.Tools = []string{"read", "read", "run_program"}
	out, err := agent.RenderAgyAgent(spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(out), "read: {eager: true}") != 1 {
		t.Fatalf("render =\n%s", out)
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
	profile, err := agent.InstallAgyAgent(agentDir, home, "", testSpec(), "run-2")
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

func TestInstallLinksTheChosenAccountToken(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	const token = `{"token":{"access_token":"work-token"}}`
	workToken := agent.AgyAccountTokenPath(agentDir, "work")
	if err := os.MkdirAll(filepath.Dir(workToken), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workToken, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	homeApp := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(homeApp, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(homeApp, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeApp, "antigravity-oauth-token"), []byte("home-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile, err := agent.InstallAgyAgent(agentDir, home, "work", testSpec(), "run-work")
	if err != nil {
		t.Fatal(err)
	}
	accountApp := filepath.Join(agentDir, "agy", "accounts", "work", "antigravity-cli")
	link := filepath.Join(profile.GeminiDir, "antigravity-cli")
	current, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if current != accountApp {
		t.Fatalf("symlink = %q, want %q", current, accountApp)
	}
	accountToken := filepath.Join(accountApp, "antigravity-oauth-token")
	copied, err := os.ReadFile(accountToken)
	if err != nil {
		t.Fatal(err)
	}
	if string(copied) != token {
		t.Fatalf("account token = %q, want %q", copied, token)
	}
	info, err := os.Lstat(accountToken)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("account token mode = %v, want a regular file", info.Mode())
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("account token mode = %v, want 0600", info.Mode().Perm())
	}
	settingsLink, err := os.Readlink(filepath.Join(accountApp, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if settingsLink != settingsPath {
		t.Fatalf("settings link = %q, want %q", settingsLink, settingsPath)
	}
	profile, err = agent.InstallAgyAgent(agentDir, home, "", testSpec(), "run-default")
	if err != nil {
		t.Fatal(err)
	}
	current, err = os.Readlink(filepath.Join(profile.GeminiDir, "antigravity-cli"))
	if err != nil {
		t.Fatal(err)
	}
	if current != homeApp {
		t.Fatalf("default symlink = %q, want %q", current, homeApp)
	}
}

func TestInstallRejectsRealPath(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	link := filepath.Join(agentDir, "agy", "gemini", "antigravity-cli")
	if err := os.MkdirAll(link, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.InstallAgyAgent(agentDir, home, "", testSpec(), "run-3"); err == nil {
		t.Fatal("expected an error")
	}
}

func TestInstallAllowsDanglingSymlink(t *testing.T) {
	agentDir := t.TempDir()
	home := t.TempDir()
	profile, err := agent.InstallAgyAgent(agentDir, home, "", testSpec(), "run-4")
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Warnings) != 1 || !strings.Contains(profile.Warnings[0], "antigravity-cli") {
		t.Fatalf("warnings = %v", profile.Warnings)
	}
}

func TestInstallRejectsInvalidRunID(t *testing.T) {
	if _, err := agent.InstallAgyAgent(t.TempDir(), t.TempDir(), "", testSpec(), "../escape"); err == nil {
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
			profiles[i], errs[i] = agent.InstallAgyAgent(agentDir, home, "", testSpec(), fmt.Sprintf("run-%d", i))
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

type hookedAgyAccounts struct {
	*accountSecretSource
	mu      sync.Mutex
	calls   int
	entered chan struct{}
	proceed chan struct{}
}

func (s *hookedAgyAccounts) Accounts(provider string) ([]string, error) {
	s.mu.Lock()
	s.calls++
	call := s.calls
	s.mu.Unlock()
	if call == 2 {
		s.entered <- struct{}{}
		<-s.proceed
	}
	return s.accountSecretSource.Accounts(provider)
}

type agyWorkerRunner struct {
	dir          string
	mu           sync.Mutex
	calls        int
	active       int
	maxActive    int
	targets      []string
	firstStart   chan struct{}
	firstRelease chan struct{}
	secondStart  chan struct{}
}

func (r *agyWorkerRunner) Run(_ context.Context, _ string, _ []string, _ string, _ string) (string, string, error) {
	target, err := os.Readlink(filepath.Join(r.dir, "agy", "gemini", "antigravity-cli"))
	if err != nil {
		target = err.Error()
	}
	r.mu.Lock()
	r.calls++
	call := r.calls
	r.active++
	if r.active > r.maxActive {
		r.maxActive = r.active
	}
	r.targets = append(r.targets, target)
	r.mu.Unlock()
	if call == 1 && r.firstStart != nil {
		close(r.firstStart)
		if r.firstRelease != nil {
			<-r.firstRelease
		}
	}
	if call == 2 && r.secondStart != nil {
		close(r.secondStart)
	}
	r.mu.Lock()
	r.active--
	r.mu.Unlock()
	return "ok", "", nil
}

func (r *agyWorkerRunner) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *agyWorkerRunner) Targets() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.targets)
}

func (r *agyWorkerRunner) MaxActive() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.maxActive
}

func createAgyTestToken(t *testing.T, agentDir, slug string) {
	t.Helper()
	path := agent.AgyAccountTokenPath(agentDir, slug)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"token":{"access_token":"`+slug+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func executeAgyTestWorker(b agent.Backend, ctx context.Context) error {
	_, err := b.ExecuteWorker(ctx, agent.WorkerRequest{Model: "antigravity/gemini-3", Prompt: "hi"})
	return err
}

func awaitAgyTest[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func TestAGyWorkerWaitsForAnotherAccountToFinish(t *testing.T) {
	dir := t.TempDir()
	createAgyTestToken(t, dir, "work")
	createAgyTestToken(t, dir, "me")
	source := &hookedAgyAccounts{
		accountSecretSource: &accountSecretSource{accounts: map[string][]string{"antigravity": {"work", "me"}}},
		entered:             make(chan struct{}),
		proceed:             make(chan struct{}),
	}
	runner := &agyWorkerRunner{dir: dir, firstStart: make(chan struct{}), firstRelease: make(chan struct{})}
	registry := agent.NewBackendRegistry(agent.BackendDeps{Secrets: source, AgentDir: dir, Runner: runner})
	b, ok := registry.Backend("antigravity")
	if !ok {
		t.Fatal("Backend(antigravity) is missing")
	}
	firstCtx := llm.WithAccount(context.Background(), "antigravity", "work")
	firstDone := make(chan error, 1)
	go func() { firstDone <- executeAgyTestWorker(b, firstCtx) }()
	awaitAgyTest(t, runner.firstStart, "the work account to start")
	secondCtx, cancelSecond := context.WithCancel(llm.WithAccount(context.Background(), "antigravity", "me"))
	secondDone := make(chan error, 1)
	go func() { secondDone <- executeAgyTestWorker(b, secondCtx) }()
	awaitAgyTest(t, source.entered, "the second worker to resolve its account")
	cancelSecond()
	close(source.proceed)
	err := awaitAgyTest(t, secondDone, "the waiting worker to stop")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting worker err = %v, want context.Canceled", err)
	}
	if got := runner.Calls(); got != 1 {
		t.Fatalf("runner calls = %d, want 1 while work is active", got)
	}
	link := filepath.Join(dir, "agy", "gemini", "antigravity-cli")
	workTarget := filepath.Join(dir, "agy", "accounts", "work", "antigravity-cli")
	if target, err := os.Readlink(link); err != nil || target != workTarget {
		t.Fatalf("link = %q, %v, want %q while work is active", target, err, workTarget)
	}
	close(runner.firstRelease)
	if err := awaitAgyTest(t, firstDone, "the work worker to finish"); err != nil {
		t.Fatalf("work worker err = %v", err)
	}
	meCtx := llm.WithAccount(context.Background(), "antigravity", "me")
	if err := executeAgyTestWorker(b, meCtx); err != nil {
		t.Fatalf("me worker err = %v", err)
	}
	meTarget := filepath.Join(dir, "agy", "accounts", "me", "antigravity-cli")
	if got := runner.Targets(); !slices.Equal(got, []string{workTarget, meTarget}) {
		t.Fatalf("link targets = %v, want %v", got, []string{workTarget, meTarget})
	}
	if got := runner.MaxActive(); got != 1 {
		t.Fatalf("max active agy runs = %d, want 1", got)
	}
}

func TestAGyWorkerAllowsTwoRunsOnTheSameAccount(t *testing.T) {
	dir := t.TempDir()
	createAgyTestToken(t, dir, "work")
	source := &accountSecretSource{accounts: map[string][]string{"antigravity": {"work", "me"}}}
	runner := &agyWorkerRunner{dir: dir, firstStart: make(chan struct{}), firstRelease: make(chan struct{}), secondStart: make(chan struct{})}
	registry := agent.NewBackendRegistry(agent.BackendDeps{Secrets: source, AgentDir: dir, Runner: runner})
	b, ok := registry.Backend("antigravity")
	if !ok {
		t.Fatal("Backend(antigravity) is missing")
	}
	ctx := llm.WithAccount(context.Background(), "antigravity", "work")
	firstDone := make(chan error, 1)
	go func() { firstDone <- executeAgyTestWorker(b, ctx) }()
	awaitAgyTest(t, runner.firstStart, "the first work worker to start")
	secondDone := make(chan error, 1)
	go func() { secondDone <- executeAgyTestWorker(b, ctx) }()
	awaitAgyTest(t, runner.secondStart, "the second work worker to start")
	close(runner.firstRelease)
	if err := awaitAgyTest(t, firstDone, "the first work worker to finish"); err != nil {
		t.Fatalf("first work worker err = %v", err)
	}
	if err := awaitAgyTest(t, secondDone, "the second work worker to finish"); err != nil {
		t.Fatalf("second work worker err = %v", err)
	}
	if got := runner.MaxActive(); got != 2 {
		t.Fatalf("max active agy runs = %d, want 2 for two runs on work", got)
	}
	workTarget := filepath.Join(dir, "agy", "accounts", "work", "antigravity-cli")
	if got := runner.Targets(); !slices.Equal(got, []string{workTarget, workTarget}) {
		t.Fatalf("link targets = %v, want %v", got, []string{workTarget, workTarget})
	}
}

func TestAGyWorkerUsesTheDefaultAccountWhenUnset(t *testing.T) {
	dir := t.TempDir()
	createAgyTestToken(t, dir, "work")
	createAgyTestToken(t, dir, "me")
	source := &accountSecretSource{accounts: map[string][]string{"antigravity": {"work", "me"}}}
	runner := &agyWorkerRunner{dir: dir}
	registry := agent.NewBackendRegistry(agent.BackendDeps{Secrets: source, AgentDir: dir, Runner: runner})
	b, ok := registry.Backend("antigravity")
	if !ok {
		t.Fatal("Backend(antigravity) is missing")
	}
	if err := executeAgyTestWorker(b, context.Background()); err != nil {
		t.Fatalf("worker err = %v", err)
	}
	workTarget := filepath.Join(dir, "agy", "accounts", "work", "antigravity-cli")
	if got := runner.Targets(); !slices.Equal(got, []string{workTarget}) {
		t.Fatalf("link targets = %v, want %v", got, []string{workTarget})
	}
}

func TestAGyWorkerUsesTheDefaultAccountForAnUnknownChoice(t *testing.T) {
	dir := t.TempDir()
	createAgyTestToken(t, dir, "work")
	createAgyTestToken(t, dir, "me")
	source := &accountSecretSource{accounts: map[string][]string{"antigravity": {"work", "me"}}}
	runner := &agyWorkerRunner{dir: dir}
	registry := agent.NewBackendRegistry(agent.BackendDeps{Secrets: source, AgentDir: dir, Runner: runner})
	b, ok := registry.Backend("antigravity")
	if !ok {
		t.Fatal("Backend(antigravity) is missing")
	}
	ctx := llm.WithAccount(context.Background(), "antigravity", "ghost")
	if err := executeAgyTestWorker(b, ctx); err != nil {
		t.Fatalf("worker err = %v", err)
	}
	workTarget := filepath.Join(dir, "agy", "accounts", "work", "antigravity-cli")
	if got := runner.Targets(); !slices.Equal(got, []string{workTarget}) {
		t.Fatalf("link targets = %v, want %v", got, []string{workTarget})
	}
}

func TestAGyRuntimeUsesTheDefaultAccountWhenUnset(t *testing.T) {
	dir := t.TempDir()
	createAgyTestToken(t, dir, "work")
	createAgyTestToken(t, dir, "me")
	source := &accountSecretSource{accounts: map[string][]string{"antigravity": {"work", "me"}}}
	registry := agent.NewBackendRegistry(agent.BackendDeps{Secrets: source, AgentDir: dir})
	b, ok := registry.Backend("antigravity")
	if !ok {
		t.Fatal("Backend(antigravity) is missing")
	}
	spec, err := b.PrepareRuntime(context.Background(), agent.RuntimeEnv{
		RunID:     "run-default",
		AgentDir:  dir,
		Home:      t.TempDir(),
		AgentSpec: agySpec(),
	})
	if err != nil {
		t.Fatalf("PrepareRuntime err = %v", err)
	}
	defer spec.Cleanup()
	link := filepath.Join(dir, "agy", "gemini", "antigravity-cli")
	workTarget := filepath.Join(dir, "agy", "accounts", "work", "antigravity-cli")
	if target, err := os.Readlink(link); err != nil || target != workTarget {
		t.Fatalf("link = %q, %v, want %q", target, err, workTarget)
	}
}

func TestAGyWorkerRejectsAMissingAccountToken(t *testing.T) {
	dir := t.TempDir()
	createAgyTestToken(t, dir, "work")
	source := &accountSecretSource{accounts: map[string][]string{"antigravity": {"work", "me"}}}
	runner := &agyWorkerRunner{dir: dir}
	registry := agent.NewBackendRegistry(agent.BackendDeps{Secrets: source, AgentDir: dir, Runner: runner})
	b, ok := registry.Backend("antigravity")
	if !ok {
		t.Fatal("Backend(antigravity) is missing")
	}
	workCtx := llm.WithAccount(context.Background(), "antigravity", "work")
	if err := executeAgyTestWorker(b, workCtx); err != nil {
		t.Fatalf("work worker err = %v", err)
	}
	link := filepath.Join(dir, "agy", "gemini", "antigravity-cli")
	workTarget := filepath.Join(dir, "agy", "accounts", "work", "antigravity-cli")
	if target, err := os.Readlink(link); err != nil || target != workTarget {
		t.Fatalf("link = %q, %v, want %q", target, err, workTarget)
	}
	meCtx := llm.WithAccount(context.Background(), "antigravity", "me")
	err := executeAgyTestWorker(b, meCtx)
	if !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("missing token err = %v, want llm.ErrNoKey", err)
	}
	if got := runner.Calls(); got != 1 {
		t.Fatalf("runner calls = %d, want 1 because the missing token stops the run", got)
	}
	if _, err := os.Lstat(link); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("link after missing token = %v, want it removed", err)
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
