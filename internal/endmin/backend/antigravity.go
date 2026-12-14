package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/agycatalog"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	// antigravityRuntimeKey is the runtime key shared by every antigravity
	// provider. One agy CLI subprocess serves every Antigravity model, so
	// switching models is a session change, not a runtime change.
	antigravityRuntimeKey = modelconfig.ProviderAntigravity

	// antigravityProviderName labels the Antigravity runtime in user-facing text.
	antigravityProviderName = agycatalog.AgyProviderName

	// defaultAgyCommand is the executable used when neither the backend nor the
	// provider names one.
	defaultAgyCommand = "agy"

	agyModelFlag      = "--model"
	agyAddDirFlag     = "--add-dir"
	agyModeFlag       = "--mode"
	agySandboxFlag    = "--sandbox"
	agySkipPermFlag   = "--dangerously-skip-permissions"
	agyOutputFormat   = "--output-format"
	agyStreamJSON     = "stream-json"
	agyPrintTimeout   = "--print-timeout"
	agyPrintFlag      = "--print"
	agyPlanMode       = "plan"
	agyPrintTimeoutSf = "%ds"
)

// antigravityBackend is the agy CLI provider. It lists models by asking agy, can
// run only when the agy binary exists, prepares an agy runtime with a generated
// agent profile and runs unattended workers as agy print subprocesses.
type antigravityBackend struct {
	name     string
	provider modelconfig.Provider
	cfg      modelconfig.Config
	policy   Policy
	agyPath  string
	runner   CommandRunner
	// lookPath answers whether the agy binary is runnable. It is a field so tests
	// can answer without touching the machine.
	lookPath func(string) (string, error)
	// catalogFunc, when set, replaces agy model discovery.
	catalogFunc func(context.Context) ([]ports.Model, error)

	// catalog lazily builds the cached agy model listing. It is only used when
	// catalogFunc is nil.
	catalogOnce sync.Once
	catalog     *agycatalog.AgyCatalog
}

var _ Backend = (*antigravityBackend)(nil)

// newAntigravityBackend builds the backend for one antigravity provider. runner
// and agyPath may be empty, in which case a real agy subprocess is used.
func newAntigravityBackend(
	name string,
	provider modelconfig.Provider,
	cfg modelconfig.Config,
	policy Policy,
	agyPath string,
	runner CommandRunner,
) *antigravityBackend {
	return &antigravityBackend{
		name:     name,
		provider: provider,
		cfg:      cfg,
		policy:   policy,
		agyPath:  agyPath,
		runner:   runner,
	}
}

// Name is the provider name, also the first half of every model key it serves.
func (b *antigravityBackend) Name() string { return b.name }

// Kind is always KindAntigravity: this backend drives the agy CLI.
func (b *antigravityBackend) Kind() Kind { return KindAntigravity }

// RuntimeKey is the single shared Antigravity runtime key.
func (b *antigravityBackend) RuntimeKey() string { return antigravityRuntimeKey }

// WireModel returns the bare model id, because agy addresses its own models
// without a provider prefix.
func (b *antigravityBackend) WireModel(id string) string {
	return strings.TrimSpace(id)
}

// command is the agy executable this backend runs: the configured path first,
// then the provider command, then the plain binary name.
func (b *antigravityBackend) command() string {
	if path := strings.TrimSpace(b.agyPath); path != "" {
		return path
	}
	if command := strings.TrimSpace(b.provider.Command); command != "" {
		return command
	}
	return defaultAgyCommand
}

// allowed applies the run policy and the config exclusion list. It is the one
// gate every method consults, so a disabled or excluded provider cannot list,
// run, prepare a runtime or execute a worker.
func (b *antigravityBackend) allowed() (bool, string) {
	if ok, why := b.policy.IsAllowed(b.name, KindAntigravity); !ok {
		return false, why
	}
	if b.cfg.Excluded(b.name) {
		return false, "provider " + b.name + " is excluded"
	}
	return true, ""
}

// lookup answers whether the agy binary can be found, using the injected
// lookPath when there is one.
func (b *antigravityBackend) lookup() (string, error) {
	if b.lookPath != nil {
		return b.lookPath(b.command())
	}
	return exec.LookPath(b.command())
}

// Models lists this provider's Antigravity models. A catalog function wins, then
// the cached agy listing, which caches successes for ten minutes and errors for
// thirty seconds. Every returned model belongs to this provider.
func (b *antigravityBackend) Models(ctx context.Context) ([]ports.Model, error) {
	if ok, _ := b.allowed(); !ok {
		return nil, nil
	}
	if b.catalogFunc != nil {
		models, err := b.catalogFunc(ctx)
		if err != nil {
			return nil, err
		}
		return b.stamp(models), nil
	}
	b.catalogOnce.Do(func() { b.catalog = agycatalog.NewAgyCatalog(agyCatalogRunner{backend: b}) })
	models, err := b.catalog.Models(ctx)
	if err != nil {
		return nil, err
	}
	return b.stamp(models), nil
}

// stamp makes every model record belong to this provider, naming it when the
// source left the name empty.
func (b *antigravityBackend) stamp(models []ports.Model) []ports.Model {
	out := make([]ports.Model, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, model := range models {
		id := strings.TrimSpace(model.ID)
		if id == "" || modelconfig.IsPattern(id) || seen[id] {
			continue
		}
		seen[id] = true
		model.Provider = b.name
		model.ID = id
		if strings.TrimSpace(model.Name) == "" {
			model.Name = id
		}
		if strings.TrimSpace(model.ProviderName) == "" {
			model.ProviderName = antigravityProviderName
		}
		out = append(out, model)
	}
	return out
}

// Runnable reports whether an Antigravity model can run now: the provider must be
// allowed and the agy binary must exist.
func (b *antigravityBackend) Runnable(_ context.Context, modelID string) (bool, string) {
	if ok, why := b.allowed(); !ok {
		return false, why
	}
	if modelconfig.IsPattern(modelID) {
		return false, "model " + modelID + " is a pattern, not a model"
	}
	if _, err := b.lookup(); err != nil {
		return false, fmt.Sprintf("the %s CLI is not installed: %v", b.command(), err)
	}
	return true, ""
}

// PrepareRuntime describes the agy runtime. When the run has an id, a fresh
// agent profile is installed so the subprocess loads endmin's agent definition.
func (b *antigravityBackend) PrepareRuntime(_ context.Context, env RuntimeEnv) (RuntimeSpec, error) {
	if ok, why := b.allowed(); !ok {
		return RuntimeSpec{}, fmt.Errorf("backend: %s: %s", b.name, why)
	}
	providerName := strings.TrimSpace(env.ProviderName)
	if providerName == "" {
		providerName = antigravityProviderName
	}
	spec := RuntimeSpec{
		Key:           antigravityRuntimeKey,
		Path:          b.command(),
		ExpectVersion: agent.VerifiedAgyVersion,
		ProviderName:  providerName,
	}
	if strings.TrimSpace(env.RunID) == "" {
		return spec, nil
	}
	profile, err := agyagent.Install(env.AgentDir, env.Home, env.AgentSpec, env.RunID)
	if err != nil {
		return RuntimeSpec{}, fmt.Errorf("backend: %s: %w", b.name, err)
	}
	if env.Logger != nil {
		for _, warning := range profile.Warnings {
			env.Logger.Warn("backend: the agy profile is incomplete", "provider", b.name, "warning", warning)
		}
	}
	spec.Agent = profile.Name
	spec.GeminiDir = profile.GeminiDir
	spec.LogFile = profile.LogFile
	// The agent definition is shared by every run that installs the same agent
	// name, so cleanup only removes this run's own log file.
	logFile := profile.LogFile
	logger := env.Logger
	spec.Cleanup = func() {
		if strings.TrimSpace(logFile) == "" {
			return
		}
		// The run is already over, so a log file that cannot be removed is
		// only worth a warning rather than failing the teardown.
		if err := os.Remove(logFile); err != nil && !errors.Is(err, os.ErrNotExist) && logger != nil {
			logger.Warn("backend: removing the agy log failed", "provider", b.name, "log", logFile, "error", err)
		}
	}
	return spec, nil
}

// ExecuteWorker runs one unattended worker turn as an agy print subprocess. The
// prompt travels as the --print argument and the caller's stdin is forwarded, so
// either transport reaches the agent.
func (b *antigravityBackend) ExecuteWorker(ctx context.Context, req WorkerRequest) (WorkerResult, error) {
	if ok, why := b.allowed(); !ok {
		return WorkerResult{}, fmt.Errorf("backend: %s: %s", b.name, why)
	}
	if ctx == nil {
		return WorkerResult{}, fmt.Errorf("backend: %s: nil context", b.name)
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		return WorkerResult{}, fmt.Errorf("backend: %s: no model", b.name)
	}
	// A model key naming another provider is not ours to run; a bare id or an
	// antigravity/<id> key both resolve to the bare id agy expects.
	if provider, id, ok := strings.Cut(model, "/"); ok {
		if provider != b.name {
			return WorkerResult{}, fmt.Errorf("backend: %s cannot run the model %q", b.name, model)
		}
		model = strings.TrimSpace(id)
	}
	if model == "" {
		return WorkerResult{}, fmt.Errorf("backend: %s: no model", b.name)
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return WorkerResult{}, fmt.Errorf("backend: %s: the worker prompt is empty", b.name)
	}
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	runner := b.runner
	if runner == nil {
		runner = agyExecRunner{}
	}
	stdout, stderr, err := runner.Run(ctx, b.command(), b.workerArgs(req, model, prompt), req.Cwd, req.Stdin)
	result := WorkerResult{
		Model:  model,
		Text:   stdout,
		Stdout: stdout,
		Stderr: stderr,
		Killed: errors.Is(ctx.Err(), context.DeadlineExceeded),
	}
	if err != nil {
		if code, ok := exitCode(err); ok {
			result.Code = code
		}
		return result, err
	}
	return result, nil
}

// workerArgs renders the agy argv for one worker turn. The model leads so the
// remaining flags can grow without changing how a model is addressed.
func (b *antigravityBackend) workerArgs(req WorkerRequest, model, prompt string) []string {
	args := make([]string, 0, 12+2*len(req.AddDirs)+len(b.provider.Args))
	args = append(args, agyModelFlag, model)
	args = append(args, b.provider.Args...)
	if req.Timeout > 0 {
		args = append(args, agyPrintTimeout, fmt.Sprintf(agyPrintTimeoutSf, int(req.Timeout/time.Second)))
	}
	for _, dir := range req.AddDirs {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			args = append(args, agyAddDirFlag, trimmed)
		}
	}
	if req.ReadOnly {
		// Scout and discover workers get a read-only plan turn instead of
		// blanket permission skips.
		args = append(args, agyModeFlag, agyPlanMode, agySandboxFlag)
	} else {
		args = append(args, agySkipPermFlag)
	}
	return append(args, agyOutputFormat, agyStreamJSON, agyPrintFlag, prompt)
}

// agyCatalogRunner adapts this package's CommandRunner to the agycatalog runner,
// which asks the same process for its model list.
type agyCatalogRunner struct {
	backend *antigravityBackend
}

// RunCommand runs agy models through the backend's runner so a configured agy
// path and an injected test runner both apply to discovery.
func (r agyCatalogRunner) RunCommand(ctx context.Context, _ string, args []string) (agycatalog.CommandOutput, error) {
	runner := r.backend.runner
	if runner == nil {
		runner = agyExecRunner{}
	}
	stdout, stderr, err := runner.Run(ctx, r.backend.command(), args, "", "")
	out := agycatalog.CommandOutput{Stdout: stdout, Stderr: stderr}
	if code, ok := exitCode(err); ok {
		out.Code = code
	}
	return out, err
}

// agyExecRunner is the default CommandRunner: a captured agy subprocess.
type agyExecRunner struct{}

// Run executes the command in cwd with the given stdin and returns its captured
// output. A non-zero exit is reported as an error carrying the exit status.
func (agyExecRunner) Run(ctx context.Context, name string, args []string, cwd string, stdin string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if strings.TrimSpace(cwd) != "" {
		cmd.Dir = cwd
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// exitCode extracts the process exit status from an error, reporting false when
// the error is not an exit status.
func exitCode(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		return exitError.ExitCode(), true
	}
	return 0, false
}
