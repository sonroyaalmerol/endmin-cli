package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	acppkg "github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func (h *Host) governanceNotices() []string {
	return h.queue.notices()
}

func (h *Host) policy() agent.PermissionPolicy {
	return &StagePolicy{host: h, profile: h.opts.AgentProfile}
}

func (h *Host) pending() int {
	return h.queue.pending()
}

func (h *Host) lastSent() []string {
	return h.queue.sentTexts()
}

func (q *runQueue) wasAborted() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.aborted
}

func (q *runQueue) sentTexts() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.sent)
}

func (q *runQueue) notices() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.governance)
}

func TestRuntimeAgentDirMatchesDefault(t *testing.T) {
	t.Setenv("ENDMIN_DIR", filepath.Join(t.TempDir(), "state"))
	want, err := DefaultAgentDir()
	if err != nil {
		t.Fatal(err)
	}
	want, err = filepath.Abs(want)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	if c.opts.agentDir != want {
		t.Fatalf("core agent dir = %q, want %q", c.opts.agentDir, want)
	}
	runtimeStore := workflow.New(c.opts.agentDir)
	t.Cleanup(func() { _ = runtimeStore.Close() })
	commandStore := workflow.New(want)
	t.Cleanup(func() { _ = commandStore.Close() })
	if runtimeStore.AgentDir != commandStore.AgentDir {
		t.Fatalf("runtime store dir = %q, command store dir = %q", runtimeStore.AgentDir, commandStore.AgentDir)
	}
}

type argvRecorder struct {
	mu    sync.Mutex
	argvs [][]string
}

func (r *argvRecorder) starter(base acp.Starter) acp.Starter {
	return func(ctx context.Context, cfg acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		r.mu.Lock()
		r.argvs = append(r.argvs, slices.Clone(args))
		r.mu.Unlock()
		return base(ctx, cfg, args)
	}
}

func (r *argvRecorder) first(t *testing.T) []string {
	t.Helper()
	testkit.WaitFor(t, 10*time.Second, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.argvs) > 0
	}, "the agy process")
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.argvs[0])
}

func flagValue(args []string, flag string) string {
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestStartRunInstallsCustomAgent(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	agentDir := t.TempDir()
	home := t.TempDir()
	recorder := &argvRecorder{}
	c, err := New(
		WithAgentDir(agentDir),
		WithStarter(recorder.starter(starter.Starter())),
		WithHome(home),
		WithLogger(slog.New(slog.DiscardHandler)),
		WithCancelGrace(500*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	run, err := c.StartRun(context.Background(), Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	args := recorder.first(t)
	wantGemini := filepath.Join(agentDir, "agy", "gemini")
	wantLog := filepath.Join(agentDir, "agy", "logs", "acp-"+run.ID()+".log")
	if got := flagValue(args, "--agent"); got != agent.AgyAgentName {
		t.Fatalf("--agent = %q in %v", got, args)
	}
	if got := flagValue(args, "--gemini-dir"); got != wantGemini {
		t.Fatalf("--gemini-dir = %q, want %q", got, wantGemini)
	}
	if got := flagValue(args, "--log-file"); got != wantLog {
		t.Fatalf("--log-file = %q, want %q", got, wantLog)
	}
	for _, flag := range []string{"--gemini-dir", "--log-file"} {
		if value := flagValue(args, flag); !filepath.IsAbs(value) {
			t.Fatalf("%s = %q, want an absolute path", flag, value)
		}
	}
	agentFile := filepath.Join(wantGemini, "config", "agents", agent.AgyAgentName, "agent.md")
	data, err := os.ReadFile(agentFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "workflow_read: {eager: true}") || !strings.Contains(string(data), "tools: []") {
		t.Fatalf("agent.md = %s", data)
	}
	link := filepath.Join(wantGemini, "antigravity-cli")
	target := filepath.Join(home, ".gemini", "antigravity-cli")
	current, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if current != target {
		t.Fatalf("antigravity-cli -> %q, want %q", current, target)
	}
}

func TestProbeModelsSkipsCustomAgent(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	recorder := &argvRecorder{}
	c, err := New(
		WithAgentDir(t.TempDir()),
		WithStarter(recorder.starter(starter.Starter())),
		WithHome(t.TempDir()),
		WithLogger(slog.New(slog.DiscardHandler)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	if _, err := c.probeModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	args := recorder.first(t)
	if got := flagValue(args, "--agent"); got != "" {
		t.Fatalf("probe models passed --agent %q in %v", got, args)
	}
}

// recordingRunner records the command names it is asked to run and answers with
// the name, so a test can see which binary a core actually spawns.
type recordingRunner struct {
	names []string
}

func (r *recordingRunner) Run(_ context.Context, name string, _ []string, _ endmin.RunOpts, _ func(string)) (endmin.Result, error) {
	r.names = append(r.names, name)
	return endmin.Result{Stdout: name}, nil
}

func TestAgyPathRunnerRewritesOnlyAgy(t *testing.T) {
	base := &recordingRunner{}
	runner := agyPathRunner{base: base, agyPath: "/opt/agy/bin/agy"}
	if _, err := runner.Run(context.Background(), "agy", []string{"models"}, endmin.RunOpts{}, nil); err != nil {
		t.Fatalf("Run(agy): %v", err)
	}
	if _, err := runner.Run(context.Background(), "git", []string{"status"}, endmin.RunOpts{}, nil); err != nil {
		t.Fatalf("Run(git): %v", err)
	}
	want := []string{"/opt/agy/bin/agy", "git"}
	if !slices.Equal(base.names, want) {
		t.Fatalf("commands = %v, want %v", base.names, want)
	}
}

func TestRunnerWithoutAgyPathIsNil(t *testing.T) {
	c := newEnvCore(t)
	if runner := c.runner(); runner != nil {
		t.Fatalf("runner = %T, want nil without agyPath, env, home and runner", runner)
	}
}

func TestRunnerWrapsTheConfiguredAgyPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake agy binary is a shell script")
	}
	fakeAgy := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nprintf 'agy %s' \"$*\"\n"), 0o700); err != nil {
		t.Fatalf("write the fake agy: %v", err)
	}
	c := newEnvCore(t, WithAgyPath("  "+fakeAgy+"  "))
	runner := c.runner()
	wrapped, ok := runner.(agyPathRunner)
	if !ok {
		t.Fatalf("runner = %T, want agyPathRunner", runner)
	}
	if wrapped.agyPath != fakeAgy {
		t.Fatalf("agyPath = %q, want the trimmed configured path", wrapped.agyPath)
	}
	result, err := runner.Run(context.Background(), "agy", []string{"models"}, endmin.RunOpts{}, nil)
	if err != nil {
		t.Fatalf("Run(agy): %v", err)
	}
	// The rewrite happens before the lookup, so the bare "agy" name resolved to the
	// configured binary instead of whatever the host has on PATH.
	if result.Stdout != "agy models" {
		t.Fatalf("stdout = %q, want the configured binary's answer", result.Stdout)
	}
}

func TestRunnerKeepsTheInjectedRunner(t *testing.T) {
	injected := &recordingRunner{}
	c := newEnvCore(t, WithRunner(injected), WithAgyPath("/opt/agy/bin/agy"))
	if runner := c.runner(); runner != injected {
		t.Fatalf("runner = %T, want the injected runner unwrapped", runner)
	}
	if _, err := c.runner().Run(context.Background(), "agy", nil, endmin.RunOpts{}, nil); err != nil {
		t.Fatalf("Run(agy): %v", err)
	}
	if want := []string{"agy"}; !slices.Equal(injected.names, want) {
		t.Fatalf("commands = %v, want %v", injected.names, want)
	}
}

func TestBridgeCallRecognizesAPIAgentToolUpdates(t *testing.T) {
	input := json.RawMessage(`{"arguments":{},"server":"workflow","tool":"read_file"}`)
	calls := []acp.ToolCallUpdate{
		{
			ToolCallID: "call-1",
			Title:      "mcp_workflow_read_file",
			Kind:       acp.ToolKindOther,
			Status:     acp.ToolStatusInProgress,
			RawInput:   input,
		},
		{
			ToolCallID: "call-1",
			Title:      "mcp_workflow_read_file",
			Kind:       acp.ToolKindOther,
			Status:     acp.ToolStatusCompleted,
			RawInput:   input,
			Content: []acp.ToolCallContent{{
				Type:    "content",
				Content: &acp.ContentBlock{Type: "text", Text: "file contents"},
			}},
		},
	}
	for _, call := range calls {
		got, ok := bridgeCall(call)
		if !ok || got != llm.ReadFileToolName {
			t.Fatalf("status %q: bridgeCall = %q, %v; want read_file, true", call.Status, got, ok)
		}
	}
}

func benchInput(size int) json.RawMessage {
	if size == 0 {
		return json.RawMessage(`{"path":"a","n":2,"ok":true}`)
	}
	var buf bytes.Buffer
	buf.WriteString(`{"path":"a","text":"`)
	buf.Write(bytes.Repeat([]byte("a"), size))
	buf.WriteString(`","items":[{"path":"b","line":1}]}`)
	return json.RawMessage(buf.Bytes())
}

func benchInputName(size int) string {
	switch size {
	case 0:
		return "small"
	case 1 << 10:
		return "1KiB"
	case 64 << 10:
		return "64KiB"
	case 1 << 20:
		return "1MiB"
	}
	return strconv.Itoa(size)
}

func BenchmarkDecodeInput(b *testing.B) {
	for _, size := range []int{0, 1 << 10, 64 << 10, 1 << 20} {
		b.Run(benchInputName(size), func(b *testing.B) {
			raw := benchInput(size)
			b.ReportAllocs()
			b.SetBytes(int64(len(raw)))
			for b.Loop() {
				if _, err := decodeInput(raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

const envSentinel = "ENDMIN_TEST_ENV_SENTINEL"

func entryValue(env []string, key string) (string, bool) {
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if ok && name == key {
			return value, true
		}
	}
	return "", false
}

func newEnvCore(t *testing.T, opts ...Option) *Core {
	t.Helper()
	base := []Option{
		WithAgentDir(t.TempDir()),
		WithLogger(slog.New(slog.DiscardHandler)),
	}
	c, err := New(append(base, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func TestMinimalEnvKeepsOnlyTheAllowlist(t *testing.T) {
	t.Setenv("LANG", "C.UTF-8")
	t.Setenv("LC_ALL", "C.UTF-8")
	t.Setenv("TZ", "UTC")
	t.Setenv("TERM", "xterm")
	t.Setenv(envSentinel, "operator-secret")
	env := MinimalEnv()
	if _, ok := entryValue(env, envSentinel); ok {
		t.Fatalf("MinimalEnv leaked an unknown variable: %v", env)
	}
	for _, key := range []string{"PATH", "LANG", "LC_ALL", "TZ", "TERM"} {
		if _, ok := entryValue(env, key); !ok {
			t.Errorf("MinimalEnv dropped %s: %v", key, env)
		}
	}
}

// TestMinimalEnvWindowsAllowlist exercises the Windows allowlist on any host.
// Windows environment variable names are case-insensitive, and a process started
// without SYSTEMROOT, COMSPEC or PATHEXT fails to launch at all, so those names
// must survive the scrub in whatever spelling they were set.
func TestMinimalEnvWindowsAllowlist(t *testing.T) {
	environ := []string{
		"Path=C:\\Windows\\system32",
		"systemroot=C:\\Windows",
		"windir=C:\\Windows",
		"ComSpec=C:\\Windows\\system32\\cmd.exe",
		"PATHEXT=.COM;.EXE;.BAT;.CMD",
		"USERPROFILE=C:\\Users\\dev",
		"homedrive=C:",
		"HomePath=\\Users\\dev",
		"APPDATA=C:\\Users\\dev\\AppData\\Roaming",
		"LOCALAPPDATA=C:\\Users\\dev\\AppData\\Local",
		"PROGRAMDATA=C:\\ProgramData",
		"ProgramFiles=C:\\Program Files",
		"PROGRAMFILES(X86)=C:\\Program Files (x86)",
		"TEMP=C:\\Temp",
		"tmp=C:\\Temp",
		"OS=Windows_NT",
		"NUMBER_OF_PROCESSORS=8",
		"PROCESSOR_ARCHITECTURE=AMD64",
		"HOME=C:\\Users\\dev",
		"XDG_CONFIG_HOME=C:\\Users\\dev\\.config",
		"TZ=UTC",
		"TERM=xterm",
		"LANG=en_US.UTF-8",
		"lc_all=en_US.UTF-8",
		envSentinel + "=operator-secret",
		"AWS_SECRET_ACCESS_KEY=leak",
	}
	env := minimalEnv(environ, true)
	for _, key := range []string{
		"Path", "systemroot", "windir", "ComSpec", "PATHEXT", "USERPROFILE",
		"homedrive", "HomePath", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA",
		"ProgramFiles", "PROGRAMFILES(X86)", "TEMP", "tmp", "OS",
		"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE", "HOME",
		"XDG_CONFIG_HOME", "TZ", "TERM", "LANG", "lc_all",
	} {
		if _, ok := entryValue(env, key); !ok {
			t.Errorf("windows allowlist dropped %s: %v", key, env)
		}
	}
	for _, leaked := range []string{envSentinel, "AWS_SECRET_ACCESS_KEY"} {
		if _, ok := entryValue(env, leaked); ok {
			t.Errorf("windows allowlist leaked %s: %v", leaked, env)
		}
	}
}

// TestMinimalEnvUnixKeepsWindowsVariablesOut pins that the Windows-only names are
// not smuggled into the POSIX allowlist, where they would only widen the surface
// without helping any process start.
func TestMinimalEnvUnixKeepsWindowsVariablesOut(t *testing.T) {
	env := minimalEnv([]string{"PATH=/bin", "SYSTEMROOT=C:\\Windows", "COMSPEC=cmd.exe", "PATHEXT=.EXE"}, false)
	if _, ok := entryValue(env, "PATH"); !ok {
		t.Fatalf("unix allowlist dropped PATH: %v", env)
	}
	for _, key := range []string{"SYSTEMROOT", "COMSPEC", "PATHEXT"} {
		if _, ok := entryValue(env, key); ok {
			t.Errorf("unix allowlist kept %s: %v", key, env)
		}
	}
}

func TestSubprocessEnvUsesWithEnvAsBase(t *testing.T) {
	t.Setenv(envSentinel, "operator-secret")
	c := newEnvCore(t, WithEnv(MinimalEnv()))
	env := c.subprocessEnv(nil)
	if env == nil {
		t.Fatal("subprocessEnv(nil) is nil with WithEnv")
	}
	if _, ok := entryValue(env, envSentinel); ok {
		t.Fatalf("subprocessEnv leaked the operator environment: %v", env)
	}
	merged := c.subprocessEnv([]string{"EXTRA=1"})
	if value, ok := entryValue(merged, "EXTRA"); !ok || value != "1" {
		t.Fatalf("subprocessEnv dropped the driver environment: %v", merged)
	}
	if _, ok := entryValue(merged, envSentinel); ok {
		t.Fatalf("subprocessEnv leaked the operator environment: %v", merged)
	}
}

func TestWithEnvAndHomeAppliesHomeOnTop(t *testing.T) {
	t.Setenv(envSentinel, "operator-secret")
	home := t.TempDir()
	c := newEnvCore(t, WithEnv(MinimalEnv()), WithHome(home))
	env := c.env()
	if value, ok := entryValue(env, "HOME"); !ok || value != home {
		t.Fatalf("HOME = %q, want %q", value, home)
	}
	if _, ok := entryValue(env, envSentinel); ok {
		t.Fatalf("env leaked the operator environment: %v", env)
	}
	if slices.Contains(env, envSentinel+"=operator-secret") {
		t.Fatalf("env leaked the operator environment: %v", env)
	}
}

func TestWithEnvScrubsTheDriverStarter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX /bin/true and sh")
	}
	t.Setenv(envSentinel, "operator-secret")
	var captured []string
	starter := func(_ context.Context, cfg acppkg.Config, _ []string) (io.ReadCloser, io.WriteCloser, acppkg.Command, error) {
		captured = append([]string(nil), cfg.Env...)
		return nil, nil, nil, errors.New("starter stopped")
	}
	c := newEnvCore(t, WithEnv(MinimalEnv()), WithStarter(starter), WithModel("acp/default"),
		WithProvider("acp", spec.Provider{Kind: spec.ProviderKindACP, Command: "/bin/true"}))
	_, err := c.StartRun(context.Background(), Task{Text: "hello", Cwd: t.TempDir()})
	if err == nil {
		t.Fatal("StartRun succeeded with a failing starter")
	}
	if captured == nil {
		t.Fatal("the starter never ran")
	}
	if _, ok := entryValue(captured, envSentinel); ok {
		t.Fatalf("the starter env leaked the operator environment: %v", captured)
	}
}

func TestWithEnvScrubsTheWorkerRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX /bin/true and sh")
	}
	t.Setenv(envSentinel, "operator-secret")
	c := newEnvCore(t, WithEnv(MinimalEnv()))
	runner := c.runner()
	if runner == nil {
		t.Fatal("runner is nil with WithEnv")
	}
	result, err := runner.Run(context.Background(), "sh", []string{"-c", `printf '%s' "${` + envSentinel + `:-unset}"`}, endmin.RunOpts{}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Stdout != "unset" {
		t.Fatalf("stdout = %q, want the sentinel to be scrubbed", result.Stdout)
	}
}

func TestWithoutWithEnvKeepsTheProcessEnvironment(t *testing.T) {
	t.Setenv(envSentinel, "operator-secret")
	c := newEnvCore(t)
	if got := c.subprocessEnv(nil); got != nil {
		t.Fatalf("subprocessEnv(nil) = %v, want nil", got)
	}
	if got := c.env(); got != nil {
		t.Fatalf("env = %v, want nil", got)
	}
	if runner := c.runner(); runner != nil {
		t.Fatalf("runner = %T, want the engine default", runner)
	}
}

func newHomeCore(t *testing.T, home string) *Core {
	t.Helper()
	opts := []Option{
		WithAgentDir(t.TempDir()),
		WithLogger(slog.New(slog.DiscardHandler)),
	}
	if home != "" {
		opts = append(opts, WithHome(home))
	}
	c, err := New(opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func TestHomeEnvIsolatesXDGDirs(t *testing.T) {
	home := t.TempDir()
	c := newHomeCore(t, home)
	env := c.homeEnv()
	want := map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"XDG_DATA_HOME":   filepath.Join(home, ".local", "share"),
		"XDG_CACHE_HOME":  filepath.Join(home, ".cache"),
		"XDG_STATE_HOME":  filepath.Join(home, ".local", "state"),
	}
	got := map[string]string{}
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, tracked := want[key]; tracked {
			got[key] = value
		}
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want %q", key, got[key], value)
		}
	}
}

func TestSubprocessEnvWithoutHomeIsUnchanged(t *testing.T) {
	c := newHomeCore(t, "")
	if got := c.subprocessEnv(nil); got != nil {
		t.Fatalf("subprocessEnv(nil) = %v, want nil", got)
	}
	if got := c.homeEnv(); got != nil {
		t.Fatalf("homeEnv = %v, want nil", got)
	}
	if runner := c.runner(); runner != nil {
		t.Fatalf("runner = %T, want the engine default", runner)
	}
}

func TestSubprocessEnvReplacesProcessHome(t *testing.T) {
	home := t.TempDir()
	newHomeCore(t, home)
	env := withHomeEnv([]string{"PATH=/bin", "HOME=/operator", "HOME=/operator-again", "OTHER=1"}, home)
	count := 0
	for _, entry := range env {
		switch entry {
		case "PATH=/bin", "OTHER=1":
			continue
		}
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("malformed entry %q", entry)
		}
		if key == "HOME" {
			count++
			if value != home {
				t.Fatalf("HOME entry = %q, want %q", entry, home)
			}
			continue
		}
		if !strings.HasPrefix(key, "XDG_") {
			t.Fatalf("unexpected entry %q", entry)
		}
	}
	if count != 1 {
		t.Fatalf("HOME appears %d times, want 1", count)
	}
}

func TestWorkerRunnerUsesTenantHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX sh")
	}
	home := t.TempDir()
	c := newHomeCore(t, home)
	runner := c.runner()
	if runner == nil {
		t.Fatal("runner is nil with an explicit home")
	}
	result, err := runner.Run(context.Background(), "sh", []string{"-c", `printf '%s' "$HOME"`}, endmin.RunOpts{}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Stdout != home {
		t.Fatalf("stdout = %q, want %q", result.Stdout, home)
	}
}

func newScratchCore(t *testing.T, opts ...Option) (*Core, string) {
	t.Helper()
	agentDir := t.TempDir()
	options := []Option{
		WithAgentDir(agentDir),
		WithHome(t.TempDir()),
		WithStarter(testkit.NewACPHost().Starter()),
	}
	options = append(options, opts...)
	c, err := New(options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return c, agentDir
}

func closeRuntime(t *testing.T, rt *agent.Runtime) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeScratchDir(t *testing.T) {
	c, agentDir := newScratchCore(t)
	rt, err := c.newRuntimeFromSpec(t.Context(), agent.RuntimeSpec{}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	root := rt.ScratchDir()
	prefix := filepath.Join(agentDir, "tmp") + string(filepath.Separator)
	if !strings.HasPrefix(root, prefix) {
		t.Fatalf("scratch dir = %q, want a child of %q", root, prefix)
	}
	closeRuntime(t, rt)
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scratch dir survived close: %v", err)
	}
}

func TestWithoutScratchDisablesScratchDir(t *testing.T) {
	c, _ := newScratchCore(t, WithoutScratch())
	rt, err := c.newRuntimeFromSpec(t.Context(), agent.RuntimeSpec{}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if root := rt.ScratchDir(); root != "" {
		t.Fatalf("scratch dir = %q, want empty", root)
	}
	closeRuntime(t, rt)
}

func TestResolveRunDefaultsPrecedence(t *testing.T) {
	dir := t.TempDir()
	flagDir := filepath.Join(dir, "flag")
	settingDir := filepath.Join(dir, "setting")
	taskDir := filepath.Join(dir, "task")
	tests := []struct {
		name   string
		task   Task
		opt    options
		values settingValues
		want   runDefaults
	}{
		{
			name: "built-in defaults",
			want: runDefaults{
				addDirs:           []string{},
				permissionTimeout: agent.DefaultPermissionTimeout,
				cancelGrace:       agent.DefaultCancelGrace,
				workflowType:      TypeCoding,
			},
		},
		{
			name: "settings supply the defaults",
			values: settingValues{
				effort:            "high",
				addDirs:           []string{settingDir},
				permissionTimeout: time.Minute,
				cancelGrace:       time.Second,
				steeringMode:      "all",
				followUpMode:      "all",
			},
			want: runDefaults{
				effort:            "high",
				addDirs:           []string{settingDir},
				permissionTimeout: time.Minute,
				cancelGrace:       time.Second,
				steeringMode:      "all",
				followUpMode:      "all",
				workflowType:      TypeCoding,
			},
		},
		{
			name: "options override settings",
			opt: options{
				model:             "flag/model",
				effort:            "low",
				addDirs:           []string{flagDir},
				permissionTimeout: 2 * time.Minute,
				cancelGrace:       2 * time.Second,
			},
			values: settingValues{
				effort:            "high",
				addDirs:           []string{settingDir},
				permissionTimeout: time.Minute,
				cancelGrace:       time.Second,
				steeringMode:      "all",
				followUpMode:      "all",
			},
			want: runDefaults{
				model:             "flag/model",
				effort:            "low",
				addDirs:           []string{flagDir, settingDir},
				permissionTimeout: 2 * time.Minute,
				cancelGrace:       2 * time.Second,
				steeringMode:      "all",
				followUpMode:      "all",
				workflowType:      TypeCoding,
			},
		},
		{
			name: "the task overrides everything",
			task: Task{Model: "task/model", Effort: "minimal", AddDirs: []string{taskDir}},
			opt: options{
				model:   "flag/model",
				effort:  "low",
				addDirs: []string{flagDir},
			},
			values: settingValues{
				effort:  "high",
				addDirs: []string{settingDir},
			},
			want: runDefaults{
				model:             "task/model",
				effort:            "minimal",
				addDirs:           []string{flagDir, settingDir, taskDir},
				permissionTimeout: agent.DefaultPermissionTimeout,
				cancelGrace:       agent.DefaultCancelGrace,
				workflowType:      TypeCoding,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveRunDefaults(tt.task, tt.opt, tt.values)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("defaults = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestResolveWorkflowType(t *testing.T) {
	tests := []struct {
		name    string
		task    Task
		setting string
		want    string
	}{
		{name: "task set", task: Task{WorkflowType: " Coding "}, setting: "ignored", want: "coding"},
		{name: "resume with a type", task: Task{Resume: &Resume{WorkflowType: "coding"}}, setting: "sysadmin", want: "coding"},
		{name: "legacy resume ignores the setting", task: Task{Resume: &Resume{}}, setting: "sysadmin", want: "coding"},
		{name: "no resume takes the setting", task: Task{}, setting: "sysadmin", want: "sysadmin"},
		{name: "everything empty is coding", task: Task{}, setting: "", want: "coding"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveWorkflowType(tt.task, tt.setting); got != tt.want {
				t.Fatalf("resolveWorkflowType = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSettingValuesReadTheStorePerCall(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	c := &Core{opts: options{settings: store, logger: slog.New(slog.DiscardHandler)}}
	empty := c.settingValues()
	if empty.effort != "" || len(empty.addDirs) != 0 || empty.permissionTimeout != 0 || empty.cancelGrace != 0 {
		t.Fatalf("values = %+v, want the empty defaults", empty)
	}
	if empty.steeringMode != "one-at-a-time" || empty.followUpMode != "one-at-a-time" {
		t.Fatalf("values = %+v, want the default delivery modes", empty)
	}
	if empty.workflowType != TypeCoding {
		t.Fatalf("workflowType = %q, want %q", empty.workflowType, TypeCoding)
	}
	if err := store.Set("default.effort", "high"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("permission.timeout", "90s"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("cancel.grace", "3s"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("add_dirs", filepath.Join(t.TempDir(), "shared")); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("queue.steeringMode", "all"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("queue.followUpMode", "all"); err != nil {
		t.Fatal(err)
	}
	got := c.settingValues()
	if got.effort != "high" {
		t.Fatalf("values = %+v, want the stored effort", got)
	}
	if got.permissionTimeout != 90*time.Second || got.cancelGrace != 3*time.Second {
		t.Fatalf("values = %+v, want the stored durations", got)
	}
	if len(got.addDirs) != 1 {
		t.Fatalf("addDirs = %v, want one directory", got.addDirs)
	}
	if got.steeringMode != "all" || got.followUpMode != "all" {
		t.Fatalf("values = %+v, want the stored delivery modes", got)
	}
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["zai/other"]}}`)); err != nil {
		t.Fatal(err)
	}
	cfg, err := c.modelConfig()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"zai/other"}; !slices.Equal(cfg.Chain(spec.Primary), want) {
		t.Fatalf("primary = %q, want %q", cfg.Chain(spec.Primary), want)
	}
}

func TestStartRunDoesNotPinTheSettingsModel(t *testing.T) {
	binDir := testkit.WriteAgyStub(t)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["antigravity/next"]}}`)); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		opts []Option
		want []string
	}{
		{name: "no pin without a flag", want: []string{"antigravity/next"}},
		{
			name: "the flag model",
			// The flag model must not be pinned into the role chain. It names the
			// antigravity provider so the run starts the fake agent it was given.
			opts: []Option{WithModel("antigravity/flag-model")},
			want: []string{"antigravity/next"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			starter := testkit.NewACPHost()
			starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
			opts := append([]Option{
				WithAgentDir(t.TempDir()),
				WithStarter(starter.Starter()),
				WithHome(t.TempDir()),
				WithLogger(slog.New(slog.DiscardHandler)),
				WithCancelGrace(500 * time.Millisecond),
				WithSettings(store),
			}, tt.opts...)
			c, err := New(opts...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := c.Close(ctx); err != nil {
					t.Errorf("close: %v", err)
				}
			})
			run, err := c.StartRun(context.Background(), Task{Text: "Ship the parser rewrite", Cwd: testkit.GitRepo(t)})
			if err != nil {
				t.Fatal(err)
			}
			wantModel := ""
			if len(tt.opts) > 0 {
				wantModel = "antigravity/flag-model"
			}
			if run.model != wantModel {
				t.Fatalf("run model = %q, want %q", run.model, wantModel)
			}
			cfg, err := c.modelConfig()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.Chain(spec.Primary), tt.want) {
				t.Fatalf("primary = %q, want %q", cfg.Chain(spec.Primary), tt.want)
			}
		})
	}
}

func TestTypesReturnsCodingOnly(t *testing.T) {
	types := Types()
	names := make([]string, 0, len(types))
	for _, typ := range types {
		names = append(names, typ.Name)
	}
	if !reflect.DeepEqual(names, []string{"coding"}) {
		t.Fatalf("Types() = %v, want [coding]", names)
	}
}

func TestLookupType(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		{name: "empty defaults to coding", input: "", want: TypeCoding},
		{name: "trims and lowercases", input: " Coding ", want: TypeCoding},
		{name: "coding", input: "coding", want: TypeCoding},
		{name: "unknown", input: "sysadmin", wantErr: ErrUnknownType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			typ, err := LookupType(tt.input)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("LookupType(%q) error = %v, want %v", tt.input, err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			if typ.Name != tt.want {
				t.Fatalf("LookupType(%q) = %q, want %q", tt.input, typ.Name, tt.want)
			}
		})
	}
}

func TestNewRejectsUnknownWorkflowType(t *testing.T) {
	_, err := NewHost(context.Background(), &agent.Runtime{}, Options{
		AgentDir:     t.TempDir(),
		WorkflowType: "nope",
	})
	if !errors.Is(err, ErrUnknownType) {
		t.Fatalf("New error = %v, want ErrUnknownType", err)
	}
}

func TestHostDefaultsToCodingWorkflowType(t *testing.T) {
	fixture := newFixture(t, nil)
	if got := fixture.host.WorkflowType(); got != TypeCoding {
		t.Fatalf("WorkflowType() = %q, want %q", got, TypeCoding)
	}
	if got := fixture.host.State().WorkflowType; got != TypeCoding {
		t.Fatalf("State().WorkflowType = %q, want %q", got, TypeCoding)
	}
	if got := fixture.host.Snapshot().WorkflowType; got != TypeCoding {
		t.Fatalf("Snapshot().WorkflowType = %q, want %q", got, TypeCoding)
	}
}

func TestDecodeInput(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		want  map[string]any
		fails bool
	}{
		{name: "empty", raw: "", want: map[string]any{}},
		{name: "whitespace", raw: " \n\t ", want: map[string]any{}},
		{name: "null", raw: "null", want: map[string]any{}},
		{name: "padded null", raw: " null ", want: map[string]any{}},
		{name: "object", raw: `{"path":"a","n":2,"ok":true}`, want: map[string]any{"path": "a", "n": float64(2), "ok": true}},
		{name: "padded object", raw: "\n\t{\"a\":1}\n", want: map[string]any{"a": float64(1)}},
		{name: "padded array", raw: " [] ", fails: true},
		{name: "empty object", raw: "{}", want: map[string]any{}},
		{name: "invalid", raw: `{"a":`, fails: true},
		{name: "number", raw: "5", fails: true},
		{name: "string", raw: `"text"`, fails: true},
		{name: "true", raw: "true", fails: true},
		{name: "null word", raw: `"null"`, fails: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := decodeInput(json.RawMessage(testCase.raw))
			if testCase.fails {
				if err == nil {
					t.Fatalf("decodeInput(%q) error = nil", testCase.raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeInput(%q) error = %v", testCase.raw, err)
			}
			if len(got) != len(testCase.want) {
				t.Fatalf("decodeInput(%q) = %v, want %v", testCase.raw, got, testCase.want)
			}
			for key, want := range testCase.want {
				if got[key] != want {
					t.Fatalf("decodeInput(%q)[%q] = %v, want %v", testCase.raw, key, got[key], want)
				}
			}
		})
	}
}

func TestPrimaryListSkipsNoKeyModel(t *testing.T) {
	server, srv := newChatServer(t, func(int, map[string]any) string {
		return chatReply("done", false)
	})
	t.Setenv("OLLAMA_CLOUD_API_KEY", "")
	agentDir := t.TempDir()
	cfg := endmin.ModelConfig{
		Providers: map[string]spec.Provider{"fake": {BaseURL: srv.URL, Tools: spec.BoolPtr(true)}},
		Roles:     map[spec.Role][]string{spec.Primary: {"ollama-cloud/x", "fake/y"}},
	}
	secrets := stubSecrets{"provider/fake": "fake-key"}
	var log eventLog
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = agentDir
		opts.Models = cfg
		opts.Secrets = secrets
		opts.Events = log.sink
		opts.Runnable = llm.APIRunnable(context.Background(), cfg, llm.KeyResolver{Providers: cfg.Providers, AgentDir: agentDir, Secrets: secrets})
	})
	fx.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	usable := make([]string, 0, 2)
	for _, model := range fx.host.primaryList() {
		if ok, _ := fx.host.opts.Runnable(model); ok {
			usable = append(usable, model)
		}
	}
	if len(usable) != 1 || usable[0] != "fake/y" {
		t.Fatalf("usable design models = %v, want [fake/y]", usable)
	}
	if ok, reason := fx.host.opts.Runnable("ollama-cloud/x"); ok || !strings.Contains(reason, "no API key") {
		t.Fatalf("ollama-cloud/x = (%v, %q), want a no API key skip", ok, reason)
	}
	if _, err := fx.host.NewSession(context.Background(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, fx.host, "fake/y", "design")
	log.find(t, "Design: skipped ollama-cloud/x")
	log.find(t, "no API key")
	if _, err := fx.host.Complete(context.Background(), endmin.CompleteRequest{
		Model:    endmin.ModelRef{Provider: "fake", ID: "y"},
		Messages: []endmin.Message{{Role: "user", Content: "hello"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := server.count(); got != 1 {
		t.Fatalf("chat requests = %d, want 1", got)
	}
	server.mu.Lock()
	request := server.requests[0]
	server.mu.Unlock()
	if got := request["model"]; got != "y" {
		t.Fatalf("request model = %v, want y", got)
	}
}
