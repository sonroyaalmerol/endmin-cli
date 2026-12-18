// Package settings is what the user configured, in one database under the agent
// directory: settings, provider keys, models and saved sessions. Its Manager
// keeps the agy CLI installed and up to date through the
// official installer published at https://antigravity.google/cli.
//
// It deliberately avoids reimplementing the manifest and tarball logic of the
// official installer: it downloads the published script for the host platform,
// runs it, and then uses the `agy update` subcommand the CLI itself ships. Every
// failure is a warning, never a fatal error, so a host without network access,
// bash or PowerShell still starts Endmin.
package settings

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	// DefaultInstallBaseURL is where the official agy CLI scripts are published.
	AgyInstallBaseURL = "https://antigravity.google/cli"
	// DefaultInstallTimeout bounds one install script run.
	DefaultInstallTimeout = 3 * time.Minute
	// DefaultUpdateTimeout bounds one `agy update` run.
	DefaultUpdateTimeout = 60 * time.Second
	// DefaultRetryInterval is the first backoff delay after a failed attempt. It
	// doubles on every consecutive failure up to the update interval.
	DefaultRetryInterval = 15 * time.Minute
	// DefaultProbeTimeout bounds the online probe that runs before an update.
	DefaultProbeTimeout = 3 * time.Second
	// DefaultUpdateLockRetries bounds how often `agy update` is retried when the
	// running agy binary holds a Windows lock on itself.
	DefaultUpdateLockRetries = 3
	// DefaultUpdateLockRetryDelay is the first pause between those retries.
	DefaultUpdateLockRetryDelay = 500 * time.Millisecond
	// scriptCapBytes bounds the captured installer output that is logged.
	scriptCapBytes = 16 << 10
	// maxScriptBytes bounds the downloaded installer itself.
	maxScriptBytes = 1 << 20

	goosLinux   = "linux"
	goosDarwin  = "darwin"
	goosWindows = "windows"
)

// errNoBinary reports an installer that exited cleanly without leaving a usable
// agy on the host.
var errNoBinary = errors.New("agyinstall: the installer left no agy binary")

// Config is what the caller knows about agy: where the agent state lives, an
// explicit binary path when one is configured, and the two lifecycle options.
type AgyInstallConfig struct {
	AgentDir       string
	AgyPath        string
	AutoInstall    bool
	AutoUpdate     bool
	UpdateInterval time.Duration
	// RetryInterval is the first backoff delay after a failure. Zero selects
	// DefaultRetryInterval.
	RetryInterval time.Duration
	// InstallBaseURL overrides where the installer is fetched from. An empty
	// value keeps the manager default.
	InstallBaseURL string
	Logger         *slog.Logger
}

// Result reports what Ensure did, so a caller can pass AgyPath to the core
// without re-running discovery.
type AgyInstallResult struct {
	AgyPath   string
	Installed bool
	Updated   bool
	Skipped   bool
}

// RunFunc is the procexec shape the manager runs installers and updaters with.
type AgyInstallRunFunc func(ctx context.Context, dir string, argv []string, env []string, timeout time.Duration, capBytes int) (basepkg.RunResult, error)

// Manager finds, installs and updates the agy CLI. Every side effect it needs is
// a field, so the whole lifecycle can be exercised without a network or a real
// installer.
type AgyInstallManager struct {
	GOOS           string
	GOARCH         string
	HTTPClient     *http.Client
	LookPath       func(string) (string, error)
	RunCommand     AgyInstallRunFunc
	Now            func() time.Time
	UserHomeDir    func() (string, error)
	Getenv         func(string) string
	InstallBaseURL string
	// ManifestBaseURL is where the Go-native fallback reads platform manifests
	// from. An empty value selects DefaultManifestBaseURL.
	ManifestBaseURL string
	// IsMusl reports whether the host links musl instead of glibc.
	IsMusl func() bool
	// CheckOnline is the network probe that runs before `agy update`. A nil
	// value probes InstallBaseURL over HTTP.
	CheckOnline func(context.Context) error
	// Sleep waits for d or until ctx is cancelled. A nil value uses a timer.
	Sleep                func(context.Context, time.Duration) error
	InstallTimeout       time.Duration
	UpdateTimeout        time.Duration
	ProbeTimeout         time.Duration
	UpdateLockRetries    int
	UpdateLockRetryDelay time.Duration
}

// NewManager returns a Manager wired to the real host. The HTTP client is the
// default one on purpose: the installer download must honour the operator's
// proxy configuration.
func NewAgyInstallManager() *AgyInstallManager {
	return &AgyInstallManager{
		GOOS:                 runtime.GOOS,
		GOARCH:               runtime.GOARCH,
		HTTPClient:           http.DefaultClient,
		LookPath:             exec.LookPath,
		RunCommand:           basepkg.RunCommand,
		Now:                  time.Now,
		UserHomeDir:          os.UserHomeDir,
		Getenv:               os.Getenv,
		InstallBaseURL:       AgyInstallBaseURL,
		ManifestBaseURL:      AgyManifestBaseURL,
		IsMusl:               defaultIsMusl,
		InstallTimeout:       DefaultInstallTimeout,
		UpdateTimeout:        DefaultUpdateTimeout,
		ProbeTimeout:         DefaultProbeTimeout,
		UpdateLockRetries:    DefaultUpdateLockRetries,
		UpdateLockRetryDelay: DefaultUpdateLockRetryDelay,
		Sleep:                defaultSleep,
	}
}

// withDefaults fills in a zero-valued Manager so a Manager literal built in a
// test still behaves. It never mutates the receiver.
func (m *AgyInstallManager) withDefaults() *AgyInstallManager {
	out := *m
	if out.GOOS == "" {
		out.GOOS = runtime.GOOS
	}
	if out.GOARCH == "" {
		out.GOARCH = runtime.GOARCH
	}
	if out.HTTPClient == nil {
		out.HTTPClient = http.DefaultClient
	}
	if out.LookPath == nil {
		out.LookPath = exec.LookPath
	}
	if out.RunCommand == nil {
		out.RunCommand = basepkg.RunCommand
	}
	if out.Now == nil {
		out.Now = time.Now
	}
	if out.UserHomeDir == nil {
		out.UserHomeDir = os.UserHomeDir
	}
	if out.Getenv == nil {
		out.Getenv = os.Getenv
	}
	if strings.TrimSpace(out.InstallBaseURL) == "" {
		out.InstallBaseURL = AgyInstallBaseURL
	}
	out.InstallBaseURL = strings.TrimRight(out.InstallBaseURL, "/")
	if strings.TrimSpace(out.ManifestBaseURL) == "" {
		out.ManifestBaseURL = AgyManifestBaseURL
	}
	out.ManifestBaseURL = strings.TrimRight(out.ManifestBaseURL, "/")
	if out.IsMusl == nil {
		out.IsMusl = defaultIsMusl
	}
	if out.InstallTimeout <= 0 {
		out.InstallTimeout = DefaultInstallTimeout
	}
	if out.UpdateTimeout <= 0 {
		out.UpdateTimeout = DefaultUpdateTimeout
	}
	if out.ProbeTimeout <= 0 {
		out.ProbeTimeout = DefaultProbeTimeout
	}
	if out.UpdateLockRetries <= 0 {
		out.UpdateLockRetries = DefaultUpdateLockRetries
	}
	if out.UpdateLockRetryDelay <= 0 {
		out.UpdateLockRetryDelay = DefaultUpdateLockRetryDelay
	}
	if out.Sleep == nil {
		out.Sleep = defaultSleep
	}
	return &out
}

// online runs the network probe. A Manager without an explicit CheckOnline
// probes InstallBaseURL, which is re-read on every call so an override applied
// after withDefaults is honoured.
func (m *AgyInstallManager) online(ctx context.Context) error {
	if m.CheckOnline != nil {
		return m.CheckOnline(ctx)
	}
	return probeOnline(ctx, m.HTTPClient, m.InstallBaseURL, m.ProbeTimeout)
}

// defaultSleep waits for d or until ctx is cancelled, whichever comes first. A
// timer with an explicit Stop keeps the wait interruptible without leaking the
// timer into the runtime.
func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// probeOnline reports whether the network can reach base. Any HTTP response
// counts as online, even an error status: only a transport failure (DNS, dial,
// TLS, timeout) means the host cannot update right now.
func probeOnline(ctx context.Context, client *http.Client, base string, timeout time.Duration) error {
	if strings.TrimSpace(base) == "" {
		return errors.New("agyinstall: no base URL to probe")
	}
	probeCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		probeCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(probeCtx, http.MethodHead, base, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	// A probe is a connectivity check, not a download: the body is drained so the
	// connection can be reused, and the close error is joined rather than dropped.
	_, drainErr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxScriptBytes))
	return errors.Join(drainErr, resp.Body.Close())
}

// Ensure resolves the agy CLI, installing it when it is missing and updating it
// when it is present. It never returns an error: a failed lifecycle step is
// logged and the caller carries on without a managed binary.
func (m *AgyInstallManager) Ensure(ctx context.Context, cfg AgyInstallConfig) AgyInstallResult {
	if ctx == nil {
		return AgyInstallResult{Skipped: true}
	}
	mgr := m.withDefaults()
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if explicit := strings.TrimSpace(cfg.AgyPath); explicit != "" {
		return AgyInstallResult{AgyPath: explicit, Skipped: true}
	}
	logger = logger.With("component", "agyinstall")
	mgr.applyInstallBaseURL(cfg.InstallBaseURL, logger)

	if path := mgr.resolve(logger); path != "" {
		return mgr.update(ctx, cfg, logger, path)
	}
	if !cfg.AutoInstall {
		logger.Debug("agy is not installed and auto-install is disabled")
		return AgyInstallResult{Skipped: true}
	}
	return mgr.install(ctx, cfg, logger)
}

// applyInstallBaseURL honours an operator override for the installer base URL.
// An invalid override is a warning, never an error: the built-in default keeps
// working, which matters because the lifecycle must never block a start.
func (m *AgyInstallManager) applyInstallBaseURL(raw string, logger *slog.Logger) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		logger.Warn("ignoring agy.install_base_url: it must be an absolute http or https URL",
			"install_base_url", trimmed,
			"error", err,
		)
		return
	}
	base := strings.TrimRight(parsed.String(), "/")
	if base == strings.TrimRight(m.InstallBaseURL, "/") {
		return
	}
	m.InstallBaseURL = base
	logger.Debug("agy installer base URL overridden", "install_base_url", base)
}

// resolve finds the agy binary: first on PATH, then at the location the official
// installer uses on this platform.
func (m *AgyInstallManager) resolve(logger *slog.Logger) string {
	if path, err := m.LookPath("agy"); err == nil && strings.TrimSpace(path) != "" {
		return strings.TrimSpace(path)
	}
	for _, candidate := range m.defaultPaths(logger) {
		if m.isExecutable(candidate) {
			return candidate
		}
	}
	return ""
}

// defaultPaths lists the paths the official installer writes to, most likely
// first.
func (m *AgyInstallManager) defaultPaths(logger *slog.Logger) []string {
	switch m.GOOS {
	case goosLinux, goosDarwin:
		home, err := m.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			if err != nil {
				logger.Debug("cannot locate the home directory", "error", err)
			}
			return nil
		}
		return []string{filepath.Join(home, ".local", "bin", "agy")}
	case goosWindows:
		localAppData := strings.TrimSpace(m.Getenv("LOCALAPPDATA"))
		if localAppData != "" {
			return []string{filepath.Join(localAppData, "agy", "bin", "agy.exe")}
		}
		home, err := m.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			if err != nil {
				logger.Debug("cannot locate the home directory", "error", err)
			}
			return nil
		}
		return []string{filepath.Join(home, "AppData", "Local", "agy", "bin", "agy.exe")}
	default:
		return nil
	}
}

// isExecutable reports whether path is a regular file that can be executed. On
func (m *AgyInstallManager) isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if m.GOOS == goosWindows || runtime.GOOS == goosWindows {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

// supported reports whether the official installer publishes a script for this
// platform.
func (m *AgyInstallManager) supported() bool {
	switch m.GOOS {
	case goosLinux, goosDarwin, goosWindows:
		return true
	default:
		return false
	}
}

// install runs the official installer under an exclusive lock, then records the
// attempt so the next start knows how fresh the binary is. A successful install
// already fetched the newest release, so no extra `agy update` follows it.
func (m *AgyInstallManager) install(ctx context.Context, cfg AgyInstallConfig, logger *slog.Logger) AgyInstallResult {
	if !m.supported() {
		logger.Warn("agy is not installed and the official installer does not support this platform", "goos", m.GOOS)
		return AgyInstallResult{Skipped: true}
	}
	if err := ctx.Err(); err != nil {
		logger.Info("agy install cancelled", "error", err)
		return AgyInstallResult{Skipped: true}
	}
	agentDir := strings.TrimSpace(cfg.AgentDir)
	if agentDir == "" {
		logger.Warn("no agent dir: the agy install runs without a lock or state")
	} else {
		release, err := lockAgentDir(agentDir, logger)
		if err != nil {
			logger.Warn("cannot prepare the agent dir for the agy install", "agent_dir", agentDir, "error", err)
			return AgyInstallResult{}
		}
		defer release()
	}
	result, err := m.installLocked(ctx, agentDir, logger)
	if err != nil {
		return AgyInstallResult{}
	}
	return result
}

// lockAgentDir creates the agent dir and takes the manage lock. The returned
// release function drops the lock and is safe to call once.
func lockAgentDir(agentDir string, logger *slog.Logger) (func(), error) {
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return nil, err
	}
	unlock, err := basepkg.LockFile(filepath.Join(agentDir, LockFileName))
	if err != nil {
		return nil, err
	}
	return func() {
		if err := unlock(); err != nil {
			logger.Warn("cannot release the agy manage lock", "error", err)
		}
	}, nil
}

// installLocked is the install body that must run while holding the manage lock.
// It re-checks for a binary first, so two processes starting together run the
// official installer only once.
func (m *AgyInstallManager) installLocked(ctx context.Context, agentDir string, logger *slog.Logger) (AgyInstallResult, error) {
	if path := m.resolve(logger); path != "" {
		logger.Debug("agy appeared while waiting for the installer lock", "path", path)
		// Another process installed it while this one waited for the lock. The
		// binary is not this process's install, and its state is already correct,
		// so neither claim nor overwrite it.
		return AgyInstallResult{AgyPath: path, Skipped: true}, nil
	}
	if !m.hasScriptTools() {
		// The host has no shell, curl or sha512 helper: the script installer
		// cannot run, so the Go-native manifest install takes over.
		logger.Warn("the official agy installer cannot run on this host", "goos", m.GOOS, "reason", "missing_tools")
		return m.installNative(ctx, agentDir, nil, logger)
	}
	scriptURL, argvFor, err := m.installCommand()
	if err != nil {
		logger.Warn("cannot prepare the official agy installer", "goos", m.GOOS, "error", err)
		return AgyInstallResult{}, err
	}
	dir, err := os.MkdirTemp("", "endmin-agy-install-*")
	if err != nil {
		logger.Warn("cannot create a temporary directory for the agy installer", "error", err)
		return AgyInstallResult{}, err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			logger.Warn("cannot remove the temporary agy installer", "dir", dir, "error", err)
		}
	}()
	scriptPath := filepath.Join(dir, filepath.Base(scriptURL))
	data, err := m.download(ctx, scriptURL, scriptPath)
	if err != nil {
		logger.Warn("cannot download the official agy installer", "url", scriptURL, "error", err)
		return m.nativeFallback(ctx, agentDir, nil, logger)
	}
	argv := argvFor(scriptPath)
	res, err := m.RunCommand(ctx, dir, argv, nil, m.InstallTimeout, scriptCapBytes)
	if err != nil {
		logger.Warn("the official agy installer could not run", "argv", argv, "error", err)
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return m.nativeFallback(ctx, agentDir, data, logger)
		}
		return AgyInstallResult{}, err
	}
	if res.Code != 0 || res.TimedOut || res.ContextErr != nil {
		logger.Warn("the official agy installer failed",
			"argv", argv,
			"exit_code", res.Code,
			"timed_out", res.TimedOut,
			"stderr", strings.TrimSpace(res.Stderr),
		)
		return AgyInstallResult{}, fmt.Errorf("agyinstall: installer exit code %d", res.Code)
	}
	path := m.resolve(logger)
	if path == "" {
		logger.Warn("the official agy installer finished but no agy binary was found")
		return AgyInstallResult{}, errNoBinary
	}
	if agentDir != "" {
		m.recordInstall(agentDir, logger)
	}
	logger.Info("agy installed with the official installer", "path", path, "agent_dir", agentDir)
	return AgyInstallResult{AgyPath: path, Installed: true}, nil
}

// nativeFallback runs the Go-native install after the script path failed. It
// returns the native error so the caller still sees a failed install.
func (m *AgyInstallManager) nativeFallback(ctx context.Context, agentDir string, scriptData []byte, logger *slog.Logger) (AgyInstallResult, error) {
	logger.Warn("falling back to the Go-native agy installer", "reason", "script_unavailable")
	return m.installNative(ctx, agentDir, scriptData, logger)
}

// recordInstall persists the attempt the install just made, so the update
// cooldown starts now instead of running `agy update` right after an install.
func (m *AgyInstallManager) recordInstall(agentDir string, logger *slog.Logger) {
	now := m.Now()
	state := updateState{LastAttemptAt: now, LastSuccessAt: now}
	if err := saveState(statePath(agentDir), state); err != nil {
		logger.Warn("cannot record the agy install state", "error", err)
	}
}

// installCommand returns the script URL and the argv builder for this platform.
// Windows prefers PowerShell and falls back to the cmd wrapper the official
// installer also publishes.
func (m *AgyInstallManager) installCommand() (string, func(string) []string, error) {
	switch m.GOOS {
	case goosLinux, goosDarwin:
		base := m.InstallBaseURL + "/install.sh"
		return base, func(script string) []string {
			return []string{"bash", script}
		}, nil
	case goosWindows:
		shell := m.powerShell()
		if shell != "" {
			url := m.InstallBaseURL + "/install.ps1"
			return url, func(script string) []string {
				return []string{shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script}
			}, nil
		}
		url := m.InstallBaseURL + "/install.cmd"
		return url, func(script string) []string {
			return []string{"cmd.exe", "/d", "/c", script}
		}, nil
	default:
		return "", nil, fmt.Errorf("agyinstall: unsupported platform %q", m.GOOS)
	}
}

// powerShell returns the PowerShell host to run the installer with, preferring
// the modern pwsh over the Windows PowerShell bundled with the OS.
func (m *AgyInstallManager) powerShell() string {
	for _, name := range []string{"pwsh", "powershell.exe"} {
		if path, err := m.LookPath(name); err == nil && strings.TrimSpace(path) != "" {
			return strings.TrimSpace(path)
		}
	}
	return ""
}

// download fetches the installer script into path and returns the bytes so the
// caller can hand them to the Go-native fallback. The request honours both the
// caller context and the install timeout. The body close is joined into the
// returned error so a failed close is never silently dropped. The payload is
// validated before it is written, so an HTML error page never reaches bash.
func (m *AgyInstallManager) download(ctx context.Context, scriptURL, path string) (data []byte, err error) {
	reqCtx := ctx
	if m.InstallTimeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, m.InstallTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, scriptURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, resp.Body.Close())
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, drainErr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxScriptBytes))
		return nil, errors.Join(fmt.Errorf("agyinstall: %s answered %s", scriptURL, resp.Status), drainErr)
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxScriptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxScriptBytes {
		return nil, fmt.Errorf("agyinstall: %s is larger than %d bytes", scriptURL, maxScriptBytes)
	}
	if err := validateScript(scriptURL, resp.Header.Get("Content-Type"), data); err != nil {
		return nil, err
	}
	if err := basepkg.WriteFileAtomic(path, data, 0o700); err != nil {
		return nil, err
	}
	return data, nil
}

// update runs `agy update` for an already resolved binary. It is a no-op that
// reports Skipped when auto-update is off or the interval has not elapsed, and
// it never blocks on another process: a held lock means somebody else is
// already updating this binary.
func (m *AgyInstallManager) update(ctx context.Context, cfg AgyInstallConfig, logger *slog.Logger, resolved string) AgyInstallResult {
	if !cfg.AutoUpdate {
		logger.Debug("agy update is disabled", "path", resolved)
		return AgyInstallResult{AgyPath: resolved, Skipped: true}
	}
	agentDir := strings.TrimSpace(cfg.AgentDir)
	if agentDir != "" {
		if err := os.MkdirAll(agentDir, 0o700); err != nil {
			logger.Warn("cannot prepare the agent dir for the agy update", "agent_dir", agentDir, "error", err)
			return AgyInstallResult{AgyPath: resolved, Skipped: true}
		}
	}
	path := ""
	if agentDir != "" {
		path = statePath(agentDir)
	}
	if state := m.readState(path, logger); m.coolingDown(cfg, state) {
		logger.Debug("agy update is not due yet", "path", resolved, "last_attempt_at", state.LastAttemptAt)
		return AgyInstallResult{AgyPath: resolved, Skipped: true}
	}
	if agentDir != "" {
		unlock, err := basepkg.TryLockFile(filepath.Join(agentDir, LockFileName))
		if err != nil {
			if errors.Is(err, basepkg.ErrLocked) {
				logger.Debug("another process is managing agy", "path", resolved)
			} else {
				logger.Warn("cannot lock the agy manager", "error", err)
			}
			return AgyInstallResult{AgyPath: resolved, Skipped: true}
		}
		defer func() {
			if err := unlock(); err != nil {
				logger.Warn("cannot release the agy manage lock", "error", err)
			}
		}()
	}
	// The cooldown is re-checked under the lock: a process that waited for it may
	// have just updated the binary. The state read here is also what the final
	// write reuses, so a failed attempt keeps the previous success timestamp.
	state := m.readState(path, logger)
	if m.coolingDown(cfg, state) {
		return AgyInstallResult{AgyPath: resolved, Skipped: true}
	}
	if err := ctx.Err(); err != nil {
		logger.Info("agy update cancelled", "error", err)
		return AgyInstallResult{AgyPath: resolved, Skipped: true}
	}
	if err := m.online(ctx); err != nil {
		if ctx.Err() != nil {
			logger.Info("agy update cancelled", "error", ctx.Err())
			return AgyInstallResult{AgyPath: resolved, Skipped: true}
		}
		logger.Warn("agy update skipped the network is unreachable", "path", resolved, "reason", "offline", "error", err)
		m.recordFailureState(&state, m.Now(), cfg.RetryInterval, cfg.UpdateInterval, logger)
		saveUpdateState(path, state, logger)
		return AgyInstallResult{AgyPath: resolved}
	}
	now := m.Now()
	res, attempts, locked, cancelled, err := m.runUpdate(ctx, resolved)
	if cancelled {
		logger.Info("agy update cancelled", "error", ctx.Err())
		return AgyInstallResult{AgyPath: resolved, Skipped: true}
	}
	if res.ContextErr != nil || ctx.Err() != nil {
		// A cancelled run says nothing about the network, so the failure counter,
		// the backoff and the attempt timestamp are all left alone: the next start
		// retries immediately instead of entering a cooldown for nothing.
		logger.Warn("agy update was cancelled", "path", resolved, "error", res.ContextErr)
		return AgyInstallResult{AgyPath: resolved, Skipped: true}
	}
	updated := err == nil && res.Code == 0 && !res.TimedOut
	if updated {
		state.LastAttemptAt = now
		state.LastSuccessAt = now
		state.ConsecutiveFailures = 0
		state.NextRetryAt = time.Time{}
		logger.Info("agy updated", "path", resolved)
		saveUpdateState(path, state, logger)
		return AgyInstallResult{AgyPath: resolved, Updated: true}
	}
	switch {
	case err != nil:
		logger.Warn("agy update could not run", "path", resolved, "error", err)
	case res.TimedOut:
		logger.Warn("agy update timed out", "path", resolved, "exit_code", res.Code, "timeout", m.UpdateTimeout)
	case locked:
		// Every retry met the Windows sharing violation a running agy or a
		// scanner raises against its own binary. The failure still counts, so the
		// next start honours the backoff instead of retrying in a tight loop.
		logger.Warn("agy update failed because the agy binary is locked",
			"path", resolved,
			"reason", "binary_locked",
			"attempts", attempts,
			"exit_code", res.Code,
			"stderr", strings.TrimSpace(res.Stderr),
		)
	default:
		logger.Warn("agy update failed", "path", resolved, "exit_code", res.Code, "attempts", attempts, "stderr", strings.TrimSpace(res.Stderr))
	}
	m.recordFailureState(&state, now, cfg.RetryInterval, cfg.UpdateInterval, logger)
	saveUpdateState(path, state, logger)
	return AgyInstallResult{AgyPath: resolved}
}

// saveUpdateState persists the state after an update attempt, logging instead of
// failing so a read-only agent dir never blocks a start.
func saveUpdateState(path string, state updateState, logger *slog.Logger) {
	if path == "" {
		return
	}
	if err := saveState(path, state); err != nil {
		logger.Warn("cannot record the agy update state", "error", err)
	}
}

// runUpdate runs `agy update`, retrying the Windows sharing violation that a
// running agy raises against its own binary. It reports the number of attempts,
// whether the last failure was that lock (so the caller can log the exact
// reason) and whether the caller context was cancelled while waiting for a
// retry, which must not count as a failure.
func (m *AgyInstallManager) runUpdate(ctx context.Context, resolved string) (res basepkg.RunResult, attempts int, locked, cancelled bool, err error) {
	attempts = 1
	for attempt := 0; ; attempt++ {
		res, err = m.RunCommand(ctx, "", []string{resolved, "update"}, nil, m.UpdateTimeout, scriptCapBytes)
		locked = m.GOOS == goosWindows && isWindowsLockError(err, res) && !res.TimedOut && ctx.Err() == nil
		if !locked || attempt >= m.UpdateLockRetries {
			break
		}
		delay := m.UpdateLockRetryDelay << attempt
		if sleepErr := m.Sleep(ctx, delay); sleepErr != nil {
			return basepkg.RunResult{}, attempts, false, true, nil
		}
		attempts++
	}
	return res, attempts, locked, false, err
}

// isWindowsLockError reports whether `agy update` failed because Windows refused
// the write against a binary that is still running or held by a scanner. Both a
// syscall error and the stderr text of the official updater are recognised,
// because the updater reports the failure as a plain message.
func isWindowsLockError(err error, res basepkg.RunResult) bool {
	if isWindowsOSLockError(err) {
		return true
	}
	if res.Code == 0 {
		return false
	}
	haystack := strings.ToLower(res.Stderr + "\n" + res.Stdout)
	for _, needle := range []string{
		"being used by another process",
		"sharing violation",
		"lock violation",
		"access is denied",
		"os error 32",
		"os error 33",
		"os error 5",
	} {
		if strings.Contains(haystack, needle) {
			return true
		}
	}
	return false
}

// recordFailureState advances the exponential backoff that follows a failed
// update. The attempt is stamped at now so a failed attempt is never retried
// sooner than the delay; the delay starts at the retry interval, doubles per
// consecutive failure and is capped by the update interval, so a long outage
// costs at most one attempt per interval.
func (m *AgyInstallManager) recordFailureState(state *updateState, now time.Time, retryBase, updateInterval time.Duration, logger *slog.Logger) {
	state.LastAttemptAt = now
	state.ConsecutiveFailures++
	delay := backoffDelay(retryBase, updateInterval, state.ConsecutiveFailures)
	state.NextRetryAt = now.Add(delay)
	logger.Debug("agy update backoff scheduled",
		"consecutive_failures", state.ConsecutiveFailures,
		"retry_in", delay,
		"next_retry_at", state.NextRetryAt,
	)
}

// backoffDelay computes retryBase * 2^(failures-1) capped by cap. The loop
// doubles instead of shifting so a large failure count cannot overflow the
// duration and wrap into a negative delay: every doubling is checked against the
// cap first, and a zero cap (an interval that never cools down) stops after
// maxBackoffDoublings so the delay stays a sane positive duration.
func backoffDelay(retryBase, cap time.Duration, failures int) time.Duration {
	if retryBase <= 0 {
		retryBase = DefaultRetryInterval
	}
	limit := cap
	delay := retryBase
	for i := 1; i < failures; i++ {
		if limit > 0 && delay >= limit {
			return limit
		}
		if i > maxBackoffDoublings || delay > maxBackoffDuration/2 {
			break
		}
		delay *= 2
	}
	if limit > 0 && delay > limit {
		return limit
	}
	return delay
}

const (
	// maxBackoffDoublings bounds the doubling loop when no interval caps it, so a
	// hostile state file cannot make the delay overflow time.Duration.
	maxBackoffDoublings = 64
	// maxBackoffDuration is the largest delay the loop may reach before it stops
	// doubling.
	maxBackoffDuration = time.Duration(1 << 62)
)

// readState loads the persisted state, logging and ignoring a corrupt file so a
// damaged state never keeps agy from being updated.
func (m *AgyInstallManager) readState(path string, logger *slog.Logger) updateState {
	if path == "" {
		return updateState{}
	}
	state, err := loadState(path)
	if err != nil {
		logger.Warn("cannot read the agy update state", "path", path, "error", err)
		return updateState{}
	}
	return state
}

// coolingDown reports whether the last attempt is still inside the update
// interval or inside a backoff delay. A zero interval means "every start", a
// missing attempt is never a cooldown, and the backoff deadline is clamped to the
// update interval so lowering the interval also shortens a pending retry.
func (m *AgyInstallManager) coolingDown(cfg AgyInstallConfig, state updateState) bool {
	if cfg.UpdateInterval <= 0 || state.LastAttemptAt.IsZero() {
		return false
	}
	now := m.Now()
	deadline := state.LastAttemptAt.Add(cfg.UpdateInterval)
	if state.ConsecutiveFailures > 0 && !state.NextRetryAt.IsZero() && state.NextRetryAt.Before(deadline) {
		deadline = state.NextRetryAt
	}
	return now.Before(deadline)
}

// statePath is where the manager keeps its state inside the agent dir.
func statePath(agentDir string) string {
	return filepath.Join(agentDir, AgyInstallStateFile)
}

// EnsureAgy runs the agy lifecycle for a serving process: it installs agy with the
// official installer when it is missing and updates it when the interval elapsed.
// It returns the resolved binary path, or an empty string when nothing was
// resolved, so the caller can still start with the host default.
func EnsureAgy(ctx context.Context, agentDir string, store *Store, logger *slog.Logger) (string, error) {
	agyPath, err := store.String("agy.path")
	if err != nil {
		return "", err
	}
	autoInstall, err := store.Bool("agy.auto_install")
	if err != nil {
		return "", err
	}
	autoUpdate, err := store.Bool("agy.auto_update")
	if err != nil {
		return "", err
	}
	updateInterval, err := store.Duration("agy.update_interval")
	if err != nil {
		return "", err
	}
	retryInterval, err := store.Duration("agy.retry_interval")
	if err != nil {
		return "", err
	}
	installBaseURL, err := store.String("agy.install_base_url")
	if err != nil {
		return "", err
	}
	result := NewAgyInstallManager().Ensure(ctx, AgyInstallConfig{
		AgentDir:       agentDir,
		AgyPath:        agyPath,
		AutoInstall:    autoInstall,
		AutoUpdate:     autoUpdate,
		UpdateInterval: updateInterval,
		RetryInterval:  retryInterval,
		InstallBaseURL: installBaseURL,
		Logger:         logger,
	})
	return result.AgyPath, nil
}

// FindAgy is where agy is now: at the path set, or where it is found. It is
// empty when agy is not here.
func FindAgy(set string) string {
	if set = strings.TrimSpace(set); set != "" {
		return set
	}
	return NewAgyInstallManager().withDefaults().resolve(slog.New(slog.DiscardHandler))
}
