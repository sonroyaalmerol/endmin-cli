package core

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"testing"

	acppkg "github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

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
		WithProvider("acp", modelconfig.Provider{Kind: modelconfig.ProviderKindACP, Command: "/bin/true"}))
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
	result, err := runner.Run(context.Background(), "sh", []string{"-c", `printf '%s' "${` + envSentinel + `:-unset}"`}, worker.RunOpts{}, nil)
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
