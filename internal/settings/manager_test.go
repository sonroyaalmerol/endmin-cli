package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const (
	shellScript = "#!/bin/sh\necho install agy\n"
	ps1Script   = "Write-Output 'install agy'\n"
	cmdScript   = "@echo off\r\necho install agy\r\n"
)

// persistedState mirrors the JSON the manager writes. It is decoded here rather
// than through an internal helper so the on-disk contract is exercised too.
type persistedState struct {
	LastAttemptAt       time.Time `json:"last_attempt_at"`
	LastSuccessAt       time.Time `json:"last_success_at"`
	ConsecutiveFailures int       `json:"consecutive_failures,omitempty"`
	NextRetryAt         time.Time `json:"next_retry_at,omitempty"`
}

// runCall records one RunCommand invocation.
type runCall struct {
	dir     string
	argv    []string
	env     []string
	timeout time.Duration
}

func (c runCall) String() string {
	return strings.Join(c.argv, " ")
}

// testHost is a fake machine: an HTTP server that publishes the official
// scripts, a PATH lookup table, a home directory, an environment map and a
// clock. Every side effect of Manager is redirected through it.
type testHost struct {
	t       *testing.T
	goos    string
	home    string
	agent   string
	manager *settings.AgyInstallManager
	server  *httptest.Server

	mu       sync.Mutex
	now      time.Time
	local    string
	lookPath map[string]string
	runs     []runCall
	sleeps   []time.Duration
	execute  func(context.Context, runCall) (base.RunResult, error)
	requests int
	paths    []string
	serve    func(http.ResponseWriter, *http.Request)
	logs     strings.Builder
}

func newHost(t *testing.T, goosName string) *testHost {
	t.Helper()
	h := &testHost{
		t:        t,
		goos:     goosName,
		home:     t.TempDir(),
		agent:    filepath.Join(t.TempDir(), "agent"),
		now:      time.Date(2024, 3, 1, 9, 30, 0, 0, time.UTC),
		lookPath: map[string]string{},
	}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.requests++
		h.paths = append(h.paths, r.URL.Path)
		serve := h.serve
		h.mu.Unlock()
		if serve != nil {
			serve(w, r)
			return
		}
		_, _ = io.WriteString(w, payloadFor(r.URL.Path))
	}))
	t.Cleanup(h.server.Close)
	h.manager = &settings.AgyInstallManager{
		GOOS:            goosName,
		GOARCH:          "amd64",
		HTTPClient:      h.server.Client(),
		LookPath:        h.lookPathFunc(),
		RunCommand:      h.runCommand,
		Now:             h.nowFunc,
		UserHomeDir:     func() (string, error) { return h.home, nil },
		Getenv:          h.getenv,
		InstallBaseURL:  h.server.URL,
		ManifestBaseURL: h.server.URL,
		IsMusl:          func() bool { return false },
		// The online probe is stubbed so an update never sends a HEAD request,
		// which would otherwise pollute the request count and paths the tests
		// assert on. The offline tests override it explicitly.
		CheckOnline:    func(context.Context) error { return nil },
		Sleep:          h.sleep,
		InstallTimeout: settings.DefaultInstallTimeout,
		UpdateTimeout:  settings.DefaultUpdateTimeout,
	}
	h.findScriptTools(goosName)
	return h
}

// sleep records a retry wait without actually waiting, so the Windows lock retry
// loop is exercised in microseconds.
func (h *testHost) sleep(_ context.Context, d time.Duration) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sleeps = append(h.sleeps, d)
	return nil
}

func (h *testHost) slept() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]time.Duration(nil), h.sleeps...)
}

// findScriptTools registers the host tools the official installer script needs,
// so the script path stays the default. Windows intentionally leaves pwsh and
// powershell.exe unset: the cmd wrapper is the platform default there, and the
// PowerShell tests opt in explicitly.
func (h *testHost) findScriptTools(goosName string) {
	switch goosName {
	case "linux", "darwin":
		for _, name := range []string{"bash", "curl", "sha512sum", "tar"} {
			h.find(name, "/usr/bin/"+name)
		}
	case "windows":
		for _, name := range []string{"cmd.exe", "curl.exe", "findstr", "certutil"} {
			h.find(name, `C:\Windows\System32\`+name)
		}
	}
}

func payloadFor(path string) string {
	switch filepath.Ext(path) {
	case ".ps1":
		return ps1Script
	case ".cmd":
		return cmdScript
	default:
		return shellScript
	}
}

// Write receives the structured logs so a test can assert that a degraded path
// warned instead of crashing.
func (h *testHost) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.logs.Write(p)
}

func (h *testHost) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(h, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func (h *testHost) config() settings.AgyInstallConfig {
	return settings.AgyInstallConfig{
		AgentDir:       h.agent,
		AutoInstall:    true,
		AutoUpdate:     true,
		UpdateInterval: 24 * time.Hour,
		Logger:         h.logger(),
	}
}

func (h *testHost) nowFunc() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *testHost) currentTime() time.Time { return h.nowFunc() }

func (h *testHost) setNow(value time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = value
}

func (h *testHost) lookPathFunc() func(string) (string, error) {
	return func(name string) (string, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if path, ok := h.lookPath[name]; ok {
			return path, nil
		}
		return "", fmt.Errorf("exec: %q: executable file not found in $PATH", name)
	}
}

func (h *testHost) find(name, path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lookPath[name] = path
}

// dropScriptTools removes every tool the official installer script needs, so the
// manager takes the Go-native manifest path.
func (h *testHost) dropScriptTools() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, name := range []string{
		"bash", "curl", "wget", "sha512sum", "shasum", "tar",
		"cmd.exe", "curl.exe", "findstr", "certutil", "pwsh", "powershell.exe", "xattr",
	} {
		delete(h.lookPath, name)
	}
}

func (h *testHost) getenv(key string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if key == "LOCALAPPDATA" {
		return h.local
	}
	return ""
}

func (h *testHost) setLocalAppData(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.local = path
}

func (h *testHost) setServe(serve func(http.ResponseWriter, *http.Request)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.serve = serve
}

func (h *testHost) setExecute(fn func(context.Context, runCall) (base.RunResult, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.execute = fn
}

func (h *testHost) runCommand(ctx context.Context, dir string, argv []string, env []string, timeout time.Duration, _ int) (base.RunResult, error) {
	call := runCall{dir: dir, argv: append([]string(nil), argv...), env: env, timeout: timeout}
	h.mu.Lock()
	h.runs = append(h.runs, call)
	execute := h.execute
	h.mu.Unlock()
	if execute != nil {
		return execute(ctx, call)
	}
	return base.RunResult{}, nil
}

func (h *testHost) calls() []runCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]runCall(nil), h.runs...)
}

func (h *testHost) requestCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.requests
}

func (h *testHost) requestedPaths() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.paths...)
}

func (h *testHost) logsContain(sub string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Contains(h.logs.String(), sub)
}

func (h *testHost) ensure(cfg settings.AgyInstallConfig) settings.AgyInstallResult {
	h.t.Helper()
	return h.manager.Ensure(context.Background(), cfg)
}

// ensureFile creates a file and its parents, returning an error so it can be
// used from the installer fake that may run on another goroutine.
func ensureFile(path string, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("#!/bin/sh\n"), perm)
}

func mustWriteFile(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	if err := ensureFile(path, perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readStateFile(t *testing.T, agentDir string) persistedState {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(agentDir, settings.AgyInstallStateFile))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var state persistedState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("decode state %q: %v", data, err)
	}
	return state
}

func writeStateFile(t *testing.T, agentDir string, state persistedState) {
	t.Helper()
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatalf("mkdir agent dir: %v", err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, settings.AgyInstallStateFile), data, 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}
}

func assertArgv(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("argv = %q, want %q", got, want)
		}
	}
}

func TestEnsureUsesTheExplicitAgyPath(t *testing.T) {
	h := newHost(t, "linux")
	h.manager.LookPath = func(string) (string, error) {
		t.Error("LookPath must not run for an explicit agy.path")
		return "", errors.New("unexpected")
	}
	h.manager.RunCommand = func(context.Context, string, []string, []string, time.Duration, int) (base.RunResult, error) {
		t.Error("RunCommand must not run for an explicit agy.path")
		return base.RunResult{}, errors.New("unexpected")
	}
	cfg := h.config()
	cfg.AgyPath = "  /opt/agy  "
	res := h.ensure(cfg)
	if res != (settings.AgyInstallResult{AgyPath: "/opt/agy", Skipped: true}) {
		t.Fatalf("result = %+v, want the trimmed explicit path skipped", res)
	}
	if h.requestCount() != 0 {
		t.Fatalf("requests = %d, want none", h.requestCount())
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("commands = %v, want none", got)
	}
}

func TestEnsureDiscoversAgyOnPath(t *testing.T) {
	h := newHost(t, "linux")
	h.find("agy", "/opt/bin/agy")
	cfg := h.config()
	cfg.AutoUpdate = false
	res := h.ensure(cfg)
	if res.AgyPath != "/opt/bin/agy" || !res.Skipped || res.Installed || res.Updated {
		t.Fatalf("result = %+v, want the PATH binary skipped", res)
	}
	if h.requestCount() != 0 {
		t.Fatalf("requests = %d, want none", h.requestCount())
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("commands = %v, want none", got)
	}
}

func TestResolveFallsBackToTheOfficialDefaultPath(t *testing.T) {
	t.Run("linux executable", func(t *testing.T) {
		h := newHost(t, "linux")
		want := filepath.Join(h.home, ".local", "bin", "agy")
		mustWriteFile(t, want, 0o755)
		cfg := h.config()
		cfg.AutoUpdate = false
		if res := h.ensure(cfg); res.AgyPath != want {
			t.Fatalf("result = %+v, want %s", res, want)
		}
	})
	t.Run("linux non executable is ignored", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows cannot represent a non-executable regular file")
		}
		h := newHost(t, "linux")
		mustWriteFile(t, filepath.Join(h.home, ".local", "bin", "agy"), 0o644)
		cfg := h.config()
		cfg.AutoInstall = false
		if res := h.ensure(cfg); res != (settings.AgyInstallResult{Skipped: true}) {
			t.Fatalf("result = %+v, want a skipped install", res)
		}
		if h.requestCount() != 0 {
			t.Fatalf("requests = %d, want none", h.requestCount())
		}
	})
	t.Run("darwin executable", func(t *testing.T) {
		h := newHost(t, "darwin")
		want := filepath.Join(h.home, ".local", "bin", "agy")
		mustWriteFile(t, want, 0o755)
		cfg := h.config()
		cfg.AutoUpdate = false
		if res := h.ensure(cfg); res.AgyPath != want {
			t.Fatalf("result = %+v, want %s", res, want)
		}
	})
	t.Run("windows LOCALAPPDATA", func(t *testing.T) {
		h := newHost(t, "windows")
		local := filepath.Join(t.TempDir(), "LocalAppData")
		h.setLocalAppData(local)
		want := filepath.Join(local, "agy", "bin", "agy.exe")
		mustWriteFile(t, want, 0o644)
		cfg := h.config()
		cfg.AutoUpdate = false
		if res := h.ensure(cfg); res.AgyPath != want {
			t.Fatalf("result = %+v, want %s", res, want)
		}
	})
	t.Run("windows home fallback", func(t *testing.T) {
		h := newHost(t, "windows")
		want := filepath.Join(h.home, "AppData", "Local", "agy", "bin", "agy.exe")
		mustWriteFile(t, want, 0o644)
		cfg := h.config()
		cfg.AutoUpdate = false
		if res := h.ensure(cfg); res.AgyPath != want {
			t.Fatalf("result = %+v, want %s", res, want)
		}
	})
}

func TestEnsureInstallsWithTheOfficialShellInstaller(t *testing.T) {
	for _, goosName := range []string{"linux", "darwin"} {
		t.Run(goosName, func(t *testing.T) {
			h := newHost(t, goosName)
			agyPath := filepath.Join(h.home, ".local", "bin", "agy")
			var downloaded string
			h.setExecute(func(_ context.Context, call runCall) (base.RunResult, error) {
				if len(call.argv) != 2 || call.argv[0] != "bash" {
					return base.RunResult{}, fmt.Errorf("unexpected installer argv %q", call.argv)
				}
				data, err := os.ReadFile(call.argv[1])
				if err != nil {
					return base.RunResult{}, err
				}
				downloaded = string(data)
				return base.RunResult{}, ensureFile(agyPath, 0o755)
			})

			res := h.ensure(h.config())
			if res.AgyPath != agyPath || !res.Installed || res.Updated || res.Skipped {
				t.Fatalf("result = %+v, want a fresh install at %s", res, agyPath)
			}
			if downloaded != shellScript {
				t.Fatalf("installer content = %q, want the served script", downloaded)
			}
			if paths := h.requestedPaths(); len(paths) != 1 || paths[0] != "/install.sh" {
				t.Fatalf("requested paths = %v, want [/install.sh]", paths)
			}
			calls := h.calls()
			if len(calls) != 1 {
				t.Fatalf("commands = %v, want only the installer", calls)
			}
			if filepath.Base(calls[0].argv[1]) != "install.sh" {
				t.Fatalf("script name = %q, want install.sh", calls[0].argv[1])
			}
			if calls[0].timeout != settings.DefaultInstallTimeout {
				t.Fatalf("install timeout = %v, want %v", calls[0].timeout, settings.DefaultInstallTimeout)
			}
			state := readStateFile(t, h.agent)
			if !state.LastAttemptAt.Equal(h.currentTime()) || !state.LastSuccessAt.Equal(h.currentTime()) {
				t.Fatalf("state = %+v, want both timestamps at %v", state, h.currentTime())
			}

			// A fresh install already fetched the newest release: the next start
			// honours the cooldown and never runs a redundant `agy update`.
			if next := h.ensure(h.config()); !next.Skipped || next.Updated || next.AgyPath != agyPath {
				t.Fatalf("second result = %+v, want a skipped update", next)
			}
			if calls := h.calls(); len(calls) != 1 {
				t.Fatalf("commands after the second start = %v, want only the installer", calls)
			}
		})
	}
}

func TestEnsureInstallsOnWindows(t *testing.T) {
	pwshPath := `C:\Program Files\PowerShell\7\pwsh.exe`
	legacyPath := `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	cases := []struct {
		name    string
		shells  map[string]string
		wantURL string
		argvFor func(script string) []string
	}{
		{
			name:    "pwsh preferred",
			shells:  map[string]string{"pwsh": pwshPath, "powershell.exe": legacyPath},
			wantURL: "/install.ps1",
			argvFor: func(script string) []string {
				return []string{pwshPath, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script}
			},
		},
		{
			name:    "powershell.exe fallback",
			shells:  map[string]string{"powershell.exe": legacyPath},
			wantURL: "/install.ps1",
			argvFor: func(script string) []string {
				return []string{legacyPath, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script}
			},
		},
		{
			name:    "cmd.exe fallback",
			wantURL: "/install.cmd",
			argvFor: func(script string) []string {
				return []string{"cmd.exe", "/d", "/c", script}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t, "windows")
			local := filepath.Join(t.TempDir(), "LocalAppData")
			h.setLocalAppData(local)
			for name, path := range tc.shells {
				h.find(name, path)
			}
			agyPath := filepath.Join(local, "agy", "bin", "agy.exe")
			var gotArgv []string
			h.setExecute(func(_ context.Context, call runCall) (base.RunResult, error) {
				gotArgv = call.argv
				return base.RunResult{}, ensureFile(agyPath, 0o644)
			})

			res := h.ensure(h.config())
			if res.AgyPath != agyPath || !res.Installed || res.Skipped {
				t.Fatalf("result = %+v, want a fresh install at %s", res, agyPath)
			}
			if paths := h.requestedPaths(); len(paths) != 1 || paths[0] != tc.wantURL {
				t.Fatalf("requested paths = %v, want [%s]", paths, tc.wantURL)
			}
			want := tc.argvFor(gotArgv[len(gotArgv)-1])
			assertArgv(t, gotArgv, want...)
		})
	}
}

func TestEnsureAcceptsAny2xxScriptResponse(t *testing.T) {
	h := newHost(t, "linux")
	h.setServe(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		if _, err := io.WriteString(w, shellScript); err != nil {
			t.Errorf("write script: %v", err)
		}
	})
	agyPath := filepath.Join(h.home, ".local", "bin", "agy")
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		return base.RunResult{}, ensureFile(agyPath, 0o755)
	})
	res := h.ensure(h.config())
	if !res.Installed || res.AgyPath != agyPath {
		t.Fatalf("result = %+v, want a fresh install at %s", res, agyPath)
	}
}

func TestEnsureSerializesConcurrentInstalls(t *testing.T) {
	h := newHost(t, "linux")
	agyPath := filepath.Join(h.home, ".local", "bin", "agy")
	var installs atomic.Int64
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		installs.Add(1)
		// Hold the manage lock long enough for the second caller to wait on it.
		time.Sleep(50 * time.Millisecond)
		return base.RunResult{}, ensureFile(agyPath, 0o755)
	})

	var wg sync.WaitGroup
	results := make([]settings.AgyInstallResult, 2)
	for i := range results {
		wg.Go(func() {
			results[i] = h.manager.Ensure(context.Background(), h.config())
		})
	}
	wg.Wait()

	if got := installs.Load(); got != 1 {
		t.Fatalf("installer ran %d times, want 1", got)
	}
	if calls := h.calls(); len(calls) != 1 {
		t.Fatalf("commands = %v, want only one installer run", calls)
	}
	var installed, skipped int
	for _, res := range results {
		switch {
		case res.Installed:
			installed++
		case res.Skipped && res.AgyPath == agyPath:
			skipped++
		}
	}
	if installed != 1 || skipped != 1 {
		t.Fatalf("results = %+v, want one install and one skip", results)
	}
	if state := readStateFile(t, h.agent); !state.LastSuccessAt.Equal(h.currentTime()) {
		t.Fatalf("state = %+v, want the winner's install timestamp", state)
	}
}

func TestInstallWithoutABinaryDoesNotRecordState(t *testing.T) {
	h := newHost(t, "linux")
	// The installer exits cleanly but never produces an agy this process can
	// find: claiming an install would start a cooldown for a binary that does
	// not exist, so the manager reports a plain failure.
	res := h.ensure(h.config())
	if res != (settings.AgyInstallResult{}) {
		t.Fatalf("result = %+v, want a non-fatal empty result", res)
	}
	if !h.logsContain("no agy binary was found") {
		t.Fatalf("logs = %q, want a warning about the missing binary", h.logs.String())
	}
	if _, err := os.Stat(filepath.Join(h.agent, settings.AgyInstallStateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an install without a binary must not record state: %v", err)
	}
}

func TestInstallDoesNotClaimABinaryItDidNotInstall(t *testing.T) {
	h := newHost(t, "linux")
	agyPath := filepath.Join(h.home, ".local", "bin", "agy")
	prior := h.currentTime().Add(-48 * time.Hour)
	writeStateFile(t, h.agent, persistedState{LastAttemptAt: prior, LastSuccessAt: prior})
	h.manager.RunCommand = func(context.Context, string, []string, []string, time.Duration, int) (base.RunResult, error) {
		t.Error("the official installer must not run when agy is present")
		return base.RunResult{}, errors.New("unexpected")
	}
	if err := os.MkdirAll(h.agent, 0o700); err != nil {
		t.Fatalf("mkdir agent dir: %v", err)
	}
	// A peer process holds the manage lock while it installs agy, so this
	// process waits and then finds the binary when it finally gets the lock.
	unlock, err := base.LockFile(filepath.Join(h.agent, settings.LockFileName))
	if err != nil {
		t.Fatalf("hold the manage lock: %v", err)
	}
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			if err := unlock(); err != nil {
				t.Errorf("unlock: %v", err)
			}
		})
	}
	defer release()

	probed := make(chan struct{})
	var once sync.Once
	h.manager.LookPath = func(string) (string, error) {
		once.Do(func() { close(probed) })
		return "", errors.New("exec: \"agy\": executable file not found in $PATH")
	}
	done := make(chan settings.AgyInstallResult, 1)
	go func() {
		done <- h.manager.Ensure(context.Background(), h.config())
	}()
	<-probed
	mustWriteFile(t, agyPath, 0o755)
	release()

	res := <-done
	if res != (settings.AgyInstallResult{AgyPath: agyPath, Skipped: true}) {
		t.Fatalf("result = %+v, want the peer's binary reported as skipped", res)
	}
	if state := readStateFile(t, h.agent); !state.LastAttemptAt.Equal(prior) || !state.LastSuccessAt.Equal(prior) {
		t.Fatalf("state = %+v, want the peer's timestamps %v untouched", state, prior)
	}
}

func TestUpdateHonoursTheInterval(t *testing.T) {
	t.Run("cooldown", func(t *testing.T) {
		h := newHost(t, "linux")
		h.find("agy", "/usr/bin/agy")
		writeStateFile(t, h.agent, persistedState{LastAttemptAt: h.currentTime().Add(-time.Hour)})
		res := h.ensure(h.config())
		if res != (settings.AgyInstallResult{AgyPath: "/usr/bin/agy", Skipped: true}) {
			t.Fatalf("result = %+v, want a skipped update", res)
		}
		if calls := h.calls(); len(calls) != 0 {
			t.Fatalf("commands = %v, want none inside the interval", calls)
		}
	})
	t.Run("interval elapsed", func(t *testing.T) {
		h := newHost(t, "linux")
		h.find("agy", "/usr/bin/agy")
		writeStateFile(t, h.agent, persistedState{
			LastAttemptAt: h.currentTime().Add(-25 * time.Hour),
			LastSuccessAt: h.currentTime().Add(-25 * time.Hour),
		})
		res := h.ensure(h.config())
		if res != (settings.AgyInstallResult{AgyPath: "/usr/bin/agy", Updated: true}) {
			t.Fatalf("result = %+v, want an update", res)
		}
		calls := h.calls()
		if len(calls) != 1 {
			t.Fatalf("commands = %v, want one agy update", calls)
		}
		assertArgv(t, calls[0].argv, "/usr/bin/agy", "update")
		if calls[0].timeout != settings.DefaultUpdateTimeout {
			t.Fatalf("update timeout = %v, want %v", calls[0].timeout, settings.DefaultUpdateTimeout)
		}
		state := readStateFile(t, h.agent)
		if !state.LastAttemptAt.Equal(h.currentTime()) || !state.LastSuccessAt.Equal(h.currentTime()) {
			t.Fatalf("state = %+v, want both timestamps at %v", state, h.currentTime())
		}
	})
	t.Run("zero interval always updates", func(t *testing.T) {
		h := newHost(t, "linux")
		h.find("agy", "/usr/bin/agy")
		writeStateFile(t, h.agent, persistedState{
			LastAttemptAt: h.currentTime(),
			LastSuccessAt: h.currentTime(),
		})
		cfg := h.config()
		cfg.UpdateInterval = 0
		res := h.ensure(cfg)
		if !res.Updated {
			t.Fatalf("result = %+v, want an update with a zero interval", res)
		}
		if calls := h.calls(); len(calls) != 1 {
			t.Fatalf("commands = %v, want one agy update", calls)
		}
	})
	t.Run("corrupt state is ignored", func(t *testing.T) {
		h := newHost(t, "linux")
		h.find("agy", "/usr/bin/agy")
		if err := os.MkdirAll(h.agent, 0o700); err != nil {
			t.Fatalf("mkdir agent dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(h.agent, settings.AgyInstallStateFile), []byte("{not json"), 0o600); err != nil {
			t.Fatalf("write corrupt state: %v", err)
		}
		res := h.ensure(h.config())
		if !res.Updated {
			t.Fatalf("result = %+v, want an update despite the corrupt state", res)
		}
		if !h.logsContain("cannot read the agy update state") {
			t.Fatalf("logs = %q, want a warning about the corrupt state", h.logs.String())
		}
	})
}

func TestUpdateSkipsWhenAnotherProcessHoldsTheLock(t *testing.T) {
	h := newHost(t, "linux")
	h.find("agy", "/usr/bin/agy")
	cfg := h.config()
	cfg.UpdateInterval = 0
	if err := os.MkdirAll(h.agent, 0o700); err != nil {
		t.Fatalf("mkdir agent dir: %v", err)
	}
	unlock, err := base.LockFile(filepath.Join(h.agent, settings.LockFileName))
	if err != nil {
		t.Fatalf("hold the manage lock: %v", err)
	}
	defer func() {
		if err := unlock(); err != nil {
			t.Errorf("unlock: %v", err)
		}
	}()

	res := h.ensure(cfg)
	if res != (settings.AgyInstallResult{AgyPath: "/usr/bin/agy", Skipped: true}) {
		t.Fatalf("result = %+v, want a non-blocking skip", res)
	}
	if calls := h.calls(); len(calls) != 0 {
		t.Fatalf("commands = %v, want none while the lock is held", calls)
	}
}

func TestFailedUpdateKeepsThePreviousSuccess(t *testing.T) {
	h := newHost(t, "linux")
	h.find("agy", "/usr/bin/agy")
	prior := h.currentTime().Add(-72 * time.Hour)
	writeStateFile(t, h.agent, persistedState{LastSuccessAt: prior})
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		return base.RunResult{Code: 3, Stderr: "network is unreachable"}, nil
	})

	res := h.ensure(h.config())
	if res.Updated || res.AgyPath != "/usr/bin/agy" {
		t.Fatalf("result = %+v, want an unapplied update that still resolves agy", res)
	}
	if !h.logsContain("level=WARN") || !h.logsContain("network is unreachable") {
		t.Fatalf("logs = %q, want a warning carrying the stderr", h.logs.String())
	}
	state := readStateFile(t, h.agent)
	if !state.LastAttemptAt.Equal(h.currentTime()) {
		t.Fatalf("last_attempt_at = %v, want %v", state.LastAttemptAt, h.currentTime())
	}
	if !state.LastSuccessAt.Equal(prior) {
		t.Fatalf("last_success_at = %v, want the previous success %v", state.LastSuccessAt, prior)
	}

	// The recorded attempt keeps the next start inside the cooldown, so an
	// offline host does not pay the timeout again.
	if again := h.ensure(h.config()); !again.Skipped {
		t.Fatalf("second result = %+v, want a skipped update", again)
	}
	if calls := h.calls(); len(calls) != 1 {
		t.Fatalf("commands = %v, want only the first failed update", calls)
	}
}

func TestInstallFailuresDegradeToWarnings(t *testing.T) {
	deadServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := deadServer.URL
	deadServer.Close()

	cases := []struct {
		name      string
		setup     func(h *testHost)
		wantCalls int
	}{
		{
			name: "transport error",
			setup: func(h *testHost) {
				h.manager.InstallBaseURL = deadURL
			},
		},
		{
			name: "script not found",
			setup: func(h *testHost) {
				h.setServe(func(w http.ResponseWriter, r *http.Request) {
					http.NotFound(w, r)
				})
			},
		},
		{
			name: "server error",
			setup: func(h *testHost) {
				h.setServe(func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, "boom", http.StatusInternalServerError)
				})
			},
		},
		{
			name: "exec error",
			setup: func(h *testHost) {
				h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
					return base.RunResult{}, errors.New("bash: not found")
				})
			},
			wantCalls: 1,
		},
		{
			name: "non-zero exit",
			setup: func(h *testHost) {
				h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
					return base.RunResult{Code: 2, Stderr: "curl: (6) could not resolve host"}, nil
				})
			},
			wantCalls: 1,
		},
		{
			name: "timeout",
			setup: func(h *testHost) {
				h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
					return base.RunResult{TimedOut: true, ContextErr: context.DeadlineExceeded}, nil
				})
			},
			wantCalls: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t, "linux")
			tc.setup(h)
			res := h.ensure(h.config())
			if res != (settings.AgyInstallResult{}) {
				t.Fatalf("result = %+v, want a non-fatal empty result", res)
			}
			if calls := h.calls(); len(calls) != tc.wantCalls {
				t.Fatalf("commands = %v, want %d", calls, tc.wantCalls)
			}
			if !h.logsContain("level=WARN") {
				t.Fatalf("logs = %q, want a warning", h.logs.String())
			}
			if _, err := os.Stat(filepath.Join(h.agent, settings.AgyInstallStateFile)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a failed install must not record state: %v", err)
			}
		})
	}
}

func TestInstallSkipsAnUnsupportedPlatform(t *testing.T) {
	h := newHost(t, "freebsd")
	res := h.ensure(h.config())
	if res != (settings.AgyInstallResult{Skipped: true}) {
		t.Fatalf("result = %+v, want a skipped install", res)
	}
	if h.requestCount() != 0 {
		t.Fatalf("requests = %d, want none on an unsupported platform", h.requestCount())
	}
	if calls := h.calls(); len(calls) != 0 {
		t.Fatalf("commands = %v, want none", calls)
	}
	if !h.logsContain("does not support this platform") {
		t.Fatalf("logs = %q, want a warning naming the platform", h.logs.String())
	}
}

func TestEnsureHonoursTheOptOuts(t *testing.T) {
	t.Run("auto install off", func(t *testing.T) {
		h := newHost(t, "linux")
		cfg := h.config()
		cfg.AutoInstall = false
		if res := h.ensure(cfg); res != (settings.AgyInstallResult{Skipped: true}) {
			t.Fatalf("result = %+v, want a skipped install", res)
		}
		if h.requestCount() != 0 {
			t.Fatalf("requests = %d, want none", h.requestCount())
		}
		if calls := h.calls(); len(calls) != 0 {
			t.Fatalf("commands = %v, want none", calls)
		}
	})
	t.Run("auto update off", func(t *testing.T) {
		h := newHost(t, "linux")
		h.find("agy", "/usr/bin/agy")
		cfg := h.config()
		cfg.AutoUpdate = false
		if res := h.ensure(cfg); res != (settings.AgyInstallResult{AgyPath: "/usr/bin/agy", Skipped: true}) {
			t.Fatalf("result = %+v, want a skipped update", res)
		}
		if calls := h.calls(); len(calls) != 0 {
			t.Fatalf("commands = %v, want none", calls)
		}
	})
	t.Run("cancelled context", func(t *testing.T) {
		h := newHost(t, "linux")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res := h.manager.Ensure(ctx, h.config())
		if res != (settings.AgyInstallResult{Skipped: true}) {
			t.Fatalf("result = %+v, want a skipped install", res)
		}
		if h.requestCount() != 0 || len(h.calls()) != 0 {
			t.Fatalf("a cancelled install must not touch the host")
		}
	})
}

func TestEnsureWorksWithoutAnAgentDir(t *testing.T) {
	h := newHost(t, "linux")
	agyPath := filepath.Join(h.home, ".local", "bin", "agy")
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		return base.RunResult{}, ensureFile(agyPath, 0o755)
	})
	cfg := h.config()
	cfg.AgentDir = ""
	res := h.ensure(cfg)
	if !res.Installed || res.AgyPath != agyPath {
		t.Fatalf("result = %+v, want an install without state", res)
	}
	if !h.logsContain("no agent dir") {
		t.Fatalf("logs = %q, want a warning about the missing agent dir", h.logs.String())
	}

	// An update without an agent dir runs every start: there is nowhere to
	// remember the last attempt.
	cfg.AgentDir = ""
	if res := h.ensure(cfg); !res.Updated {
		t.Fatalf("result = %+v, want an update without state", res)
	}
}

// lockedStderr is what the Windows updater prints when a running agy or a
// scanner holds the binary it tries to replace.
const lockedStderr = "error: The process cannot access the file because it is being used by another process. (os error 32)"

// windowsHost returns a fake Windows host with agy already on PATH.
func windowsHost(t *testing.T) *testHost {
	t.Helper()
	h := newHost(t, "windows")
	h.find("agy", `C:\Tools\agy.exe`)
	return h
}

func TestUpdateRetriesAWindowsBinaryLock(t *testing.T) {
	h := windowsHost(t)
	var runs atomic.Int64
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		if runs.Add(1) == 1 {
			return base.RunResult{Code: 1, Stderr: lockedStderr}, nil
		}
		return base.RunResult{}, nil
	})

	res := h.ensure(h.config())
	if !res.Updated || res.AgyPath != `C:\Tools\agy.exe` {
		t.Fatalf("result = %+v, want an update after the lock cleared", res)
	}
	if calls := h.calls(); len(calls) != 2 {
		t.Fatalf("commands = %v, want the failed attempt and its retry", calls)
	}
	if sleeps := h.slept(); len(sleeps) != 1 || sleeps[0] != settings.DefaultUpdateLockRetryDelay {
		t.Fatalf("sleeps = %v, want one %v pause", sleeps, settings.DefaultUpdateLockRetryDelay)
	}
	if state := readStateFile(t, h.agent); state.ConsecutiveFailures != 0 || !state.NextRetryAt.IsZero() {
		t.Fatalf("state = %+v, want a cleared backoff after the retry succeeded", state)
	}
}

func TestUpdateExhaustsTheWindowsBinaryLockRetries(t *testing.T) {
	h := windowsHost(t)
	prior := h.currentTime().Add(-72 * time.Hour)
	writeStateFile(t, h.agent, persistedState{LastSuccessAt: prior})
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		return base.RunResult{Code: 1, Stderr: lockedStderr}, nil
	})

	res := h.ensure(h.config())
	if res.Updated || res.AgyPath != `C:\Tools\agy.exe` {
		t.Fatalf("result = %+v, want a resolved binary and no update", res)
	}
	if calls := h.calls(); len(calls) != settings.DefaultUpdateLockRetries+1 {
		t.Fatalf("commands = %d, want %d", len(calls), settings.DefaultUpdateLockRetries+1)
	}
	sleeps := h.slept()
	if len(sleeps) != settings.DefaultUpdateLockRetries {
		t.Fatalf("sleeps = %v, want %d backoff waits", sleeps, settings.DefaultUpdateLockRetries)
	}
	for i := range sleeps {
		want := settings.DefaultUpdateLockRetryDelay << i
		if sleeps[i] != want {
			t.Fatalf("sleeps = %v, want an exponential wait at index %d", sleeps, i)
		}
	}
	if !h.logsContain("binary_locked") || !h.logsContain("attempts=4") {
		t.Fatalf("logs = %q, want the binary_locked warning with the attempt count", h.logs.String())
	}
	state := readStateFile(t, h.agent)
	if !state.LastSuccessAt.Equal(prior) {
		t.Fatalf("last_success_at = %v, want the previous success %v", state.LastSuccessAt, prior)
	}
	if state.ConsecutiveFailures != 1 || !state.NextRetryAt.Equal(h.currentTime().Add(settings.DefaultRetryInterval)) {
		t.Fatalf("state = %+v, want a single failure and a 15m backoff", state)
	}
}

func TestUpdateLockRetryCancellationDoesNotCountAsFailure(t *testing.T) {
	h := windowsHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.manager.Sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		return base.RunResult{Code: 1, Stderr: lockedStderr}, nil
	})

	res := h.manager.Ensure(ctx, h.config())
	if res != (settings.AgyInstallResult{AgyPath: `C:\Tools\agy.exe`, Skipped: true}) {
		t.Fatalf("result = %+v, want a skipped update", res)
	}
	if calls := h.calls(); len(calls) != 1 {
		t.Fatalf("commands = %v, want the single attempt before the cancellation", calls)
	}
	if _, err := os.Stat(filepath.Join(h.agent, settings.AgyInstallStateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a cancelled retry must not record a failure: %v", err)
	}
}

func TestUpdateOfflineSchedulesAnExponentialBackoff(t *testing.T) {
	wantDelays := []time.Duration{
		15 * time.Minute,
		30 * time.Minute,
		time.Hour,
		2 * time.Hour,
		4 * time.Hour,
	}
	h := newHost(t, "linux")
	h.find("agy", "/usr/bin/agy")
	h.manager.CheckOnline = func(context.Context) error { return errors.New("dial tcp: no route to host") }

	for i, want := range wantDelays {
		res := h.ensure(h.config())
		if res != (settings.AgyInstallResult{AgyPath: "/usr/bin/agy"}) {
			t.Fatalf("attempt %d result = %+v, want a failed update that still resolves agy", i, res)
		}
		if !h.logsContain("reason=offline") {
			t.Fatalf("logs = %q, want the offline reason", h.logs.String())
		}
		state := readStateFile(t, h.agent)
		if state.ConsecutiveFailures != i+1 {
			t.Fatalf("attempt %d consecutive failures = %d, want %d", i, state.ConsecutiveFailures, i+1)
		}
		delay := state.NextRetryAt.Sub(state.LastAttemptAt)
		if delay != want {
			t.Fatalf("attempt %d backoff = %v, want %v", i, delay, want)
		}
		// Inside the backoff the next start is skipped without a command.
		if next := h.ensure(h.config()); !next.Skipped {
			t.Fatalf("attempt %d result inside the backoff = %+v, want a skip", i, next)
		}
		h.setNow(state.NextRetryAt)
	}
	if calls := h.calls(); len(calls) != 0 {
		t.Fatalf("commands = %v, want none while offline", calls)
	}
}

func TestUpdateBackoffIsCappedAndReset(t *testing.T) {
	h := newHost(t, "linux")
	h.find("agy", "/usr/bin/agy")
	h.manager.CheckOnline = func(context.Context) error { return errors.New("offline") }
	h.setNow(h.currentTime())
	cfg := h.config()
	cfg.UpdateInterval = time.Hour
	writeStateFile(t, h.agent, persistedState{
		LastAttemptAt:       h.currentTime().Add(-2 * time.Hour),
		LastSuccessAt:       h.currentTime().Add(-2 * time.Hour),
		ConsecutiveFailures: 8,
		NextRetryAt:         h.currentTime().Add(-time.Minute),
	})

	if res := h.ensure(cfg); res != (settings.AgyInstallResult{AgyPath: "/usr/bin/agy"}) {
		t.Fatalf("result = %+v, want a failed offline update", res)
	}
	state := readStateFile(t, h.agent)
	if got := state.NextRetryAt.Sub(state.LastAttemptAt); got != time.Hour {
		t.Fatalf("backoff = %v, want the update interval cap of %v", got, time.Hour)
	}

	h.manager.CheckOnline = func(context.Context) error { return nil }
	h.setNow(state.NextRetryAt)
	res := h.ensure(cfg)
	if !res.Updated {
		t.Fatalf("result = %+v, want an update once the network is back", res)
	}
	state = readStateFile(t, h.agent)
	if state.ConsecutiveFailures != 0 || !state.NextRetryAt.IsZero() {
		t.Fatalf("state = %+v, want the backoff cleared by the success", state)
	}
}

func TestCoolingDownClampsToALoweredInterval(t *testing.T) {
	now := time.Date(2024, 3, 1, 9, 30, 0, 0, time.UTC)
	cases := []struct {
		name     string
		state    persistedState
		interval time.Duration
		// wantCooldown is whether the start must be skipped without an update.
		wantCooldown bool
	}{
		{
			name: "pending retry wins",
			state: persistedState{
				LastAttemptAt:       now.Add(-30 * time.Minute),
				ConsecutiveFailures: 3,
				NextRetryAt:         now.Add(10 * time.Hour),
			},
			interval:     24 * time.Hour,
			wantCooldown: true,
		},
		{
			name: "lowered interval shortens the retry",
			state: persistedState{
				LastAttemptAt:       now.Add(-30 * time.Minute),
				ConsecutiveFailures: 3,
				NextRetryAt:         now.Add(10 * time.Hour),
			},
			interval:     10 * time.Minute,
			wantCooldown: false,
		},
		{
			name: "zero interval always retries",
			state: persistedState{
				LastAttemptAt:       now.Add(-time.Minute),
				ConsecutiveFailures: 1,
				NextRetryAt:         now.Add(time.Hour),
			},
			interval:     0,
			wantCooldown: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t, "linux")
			h.find("agy", "/usr/bin/agy")
			h.setNow(now)
			writeStateFile(t, h.agent, tc.state)
			cfg := h.config()
			cfg.UpdateInterval = tc.interval
			if got := h.ensure(cfg).Skipped; got != tc.wantCooldown {
				t.Fatalf("skipped = %v, want %v", got, tc.wantCooldown)
			}
		})
	}
}

func TestUpdateReadsALegacyStateFile(t *testing.T) {
	h := newHost(t, "linux")
	h.find("agy", "/usr/bin/agy")
	prior := h.currentTime().Add(-25 * time.Hour)
	legacy := fmt.Sprintf(`{"last_attempt_at":%q,"last_success_at":%q}`,
		prior.Format(time.RFC3339Nano), prior.Format(time.RFC3339Nano))
	if err := os.MkdirAll(h.agent, 0o700); err != nil {
		t.Fatalf("mkdir agent dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.agent, settings.AgyInstallStateFile), []byte(legacy), 0o600); err != nil {
		t.Fatalf("write legacy state: %v", err)
	}

	res := h.ensure(h.config())
	if !res.Updated {
		t.Fatalf("result = %+v, want an update from the legacy state", res)
	}
	state := readStateFile(t, h.agent)
	if state.ConsecutiveFailures != 0 || !state.NextRetryAt.IsZero() {
		t.Fatalf("state = %+v, want a clean state", state)
	}
}

func TestUpdateProbesTheNetworkWithARealRequest(t *testing.T) {
	t.Run("reachable", func(t *testing.T) {
		h := newHost(t, "linux")
		h.find("agy", "/usr/bin/agy")
		h.manager.CheckOnline = nil
		res := h.ensure(h.config())
		if !res.Updated {
			t.Fatalf("result = %+v, want an update after a successful probe", res)
		}
		if !containsPath(h.requestedPaths(), "/") {
			t.Fatalf("requested paths = %v, want a HEAD probe", h.requestedPaths())
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		deadURL := dead.URL
		dead.Close()

		h := newHost(t, "linux")
		h.find("agy", "/usr/bin/agy")
		h.manager.CheckOnline = nil
		h.manager.InstallBaseURL = deadURL
		res := h.ensure(h.config())
		if res != (settings.AgyInstallResult{AgyPath: "/usr/bin/agy"}) {
			t.Fatalf("result = %+v, want a failed offline update", res)
		}
		if calls := h.calls(); len(calls) != 0 {
			t.Fatalf("commands = %v, want none when the probe fails", calls)
		}
		if state := readStateFile(t, h.agent); state.ConsecutiveFailures != 1 {
			t.Fatalf("state = %+v, want one recorded failure", state)
		}
	})
}

func TestEnsureResolvesAfterInstallingOnAPathLookup(t *testing.T) {
	h := newHost(t, "linux")
	installDir := t.TempDir()
	agyPath := filepath.Join(installDir, "agy")
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		if err := ensureFile(agyPath, 0o755); err != nil {
			return base.RunResult{}, err
		}
		// The official installer puts agy on PATH for the next login.
		h.find("agy", agyPath)
		return base.RunResult{}, nil
	})
	res := h.ensure(h.config())
	if !res.Installed || res.AgyPath != agyPath {
		t.Fatalf("result = %+v, want %s", res, agyPath)
	}
}
