package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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

	"github.com/sonroyaalmerol/endmin-cli/acp"
	acppkg "github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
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

// recordingRunner records the command names it is asked to run and answers with
// the name, so a test can see which binary a core actually spawns.
type recordingRunner struct {
	names []string
}

func (r *recordingRunner) Run(_ context.Context, name string, _ []string, _ endmin.RunOpts, _ func(string)) (endmin.Result, error) {
	r.names = append(r.names, name)
	return endmin.Result{Stdout: name}, nil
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
