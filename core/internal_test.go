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
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

func (h *Host) governanceNotices() []string {
	return h.queue.Notices()
}

func (h *Host) policy() agent.PermissionPolicy {
	return h.stagePolicy(h.opts.AgentProfile)
}

func (h *Host) pending() int {
	return h.queue.Pending()
}

func (h *Host) lastSent() []string {
	return h.queue.Sent()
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
	runtimeStore := workflow.New(c.opts.agentDir, coding.Contracts())
	t.Cleanup(func() { _ = runtimeStore.Close() })
	commandStore := workflow.New(want, coding.Contracts())
	t.Cleanup(func() { _ = commandStore.Close() })
	if runtimeStore.AgentDir != commandStore.AgentDir {
		t.Fatalf("runtime store dir = %q, command store dir = %q", runtimeStore.AgentDir, commandStore.AgentDir)
	}
}

// recordingRunner records the command names it is asked to run and answers with
// the name, so a test can see which binary a core actually spawns.
type recordingRunner struct {
	names []string
}

func (r *recordingRunner) Run(_ context.Context, name string, _ []string, _ adapter.RunOpts, _ func(string)) (adapter.Result, error) {
	r.names = append(r.names, name)
	return adapter.Result{Stdout: name}, nil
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
	result, err := runner.Run(context.Background(), "agy", []string{"models"}, adapter.RunOpts{}, nil)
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
	if _, err := c.runner().Run(context.Background(), "agy", nil, adapter.RunOpts{}, nil); err != nil {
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

func TestWithEnvScrubsTheDriverStarter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX /bin/true and sh")
	}
	t.Setenv(envSentinel, "operator-secret")
	var captured []string
	starter := func(_ context.Context, cfg acp.Config, _ []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		captured = append([]string(nil), cfg.Env...)
		return nil, nil, nil, errors.New("starter stopped")
	}
	c := newEnvCore(t, WithEnv([]string{"PATH=" + os.Getenv("PATH")}), WithStarter(starter), WithModel("acp/default"),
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
	result, err := runner.Run(context.Background(), "sh", []string{"-c", `printf '%s' "$HOME"`}, adapter.RunOpts{}, nil)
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
			if !slices.Equal(cfg.Chain(spec.Home), tt.want) {
				t.Fatalf("primary = %q, want %q", cfg.Chain(spec.Home), tt.want)
			}
		})
	}
}

func TestTypesListsEveryBuiltinType(t *testing.T) {
	types := buildTypes()
	names := make([]string, 0, len(types))
	for _, typ := range types {
		names = append(names, typ.Name)
	}
	if !reflect.DeepEqual(names, []string{"home", "coding", "ops"}) {
		t.Fatalf("Types() = %v, want [home coding ops]", names)
	}
}

func TestExtraTypesSkipsBuiltinsAndDuplicates(t *testing.T) {
	discovered := []adapter.Type{{Name: TypeHome}, {Name: "alpha"}, {Name: "beta"}}
	drivers := []adapter.Type{{Name: "beta"}, {Name: "gamma"}, {Name: ops.Name}, {Name: TypeCoding}}
	extra := extraTypes(discovered, drivers)
	names := make([]string, 0, len(extra))
	for _, typ := range extra {
		names = append(names, typ.Name)
	}
	if want := []string{"alpha", "beta", "gamma"}; !slices.Equal(names, want) {
		t.Fatalf("extraTypes = %v; want %v with built-in and duplicate names skipped", names, want)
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

func TestHostDefaultsToHome(t *testing.T) {
	fixture := newFixture(t, atHome)
	if got := fixture.host.WorkflowType(); got != TypeHome {
		t.Fatalf("WorkflowType() = %q, want %q", got, TypeHome)
	}
	if got := fixture.host.State().WorkflowType; got != TypeHome {
		t.Fatalf("State().WorkflowType = %q, want %q", got, TypeHome)
	}
	if got := fixture.host.Snapshot().WorkflowType; got != TypeHome {
		t.Fatalf("Snapshot().WorkflowType = %q, want %q", got, TypeHome)
	}
}
