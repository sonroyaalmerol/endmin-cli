package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const AgyAgentName = "endmin"

var (
	ErrAgyAgentFallback = errors.New("agyagent: agy could not load the custom agent and fell back to the default")

	namePattern  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	runIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type AgyAgentSpec struct {
	Name        string
	Description string
	Server      string
	Tools       []string
	Body        prompt.Text
}

type AgyProfile struct {
	Name      string
	GeminiDir string
	AgentFile string
	LogFile   string
	Warnings  []string
}

func (p AgyProfile) Args() []string {
	args := make([]string, 0, 6)
	if p.Name != "" {
		args = append(args, "--agent", p.Name)
	}
	if p.GeminiDir != "" {
		args = append(args, "--gemini-dir", p.GeminiDir)
	}
	if p.LogFile != "" {
		args = append(args, "--log-file", p.LogFile)
	}
	return args
}

func RenderAgyAgent(spec AgyAgentSpec) ([]byte, error) {
	if !namePattern.MatchString(spec.Name) {
		return nil, fmt.Errorf("agyagent: invalid agent name %q", spec.Name)
	}
	if (spec.Server != "" || len(spec.Tools) > 0) && !namePattern.MatchString(spec.Server) {
		return nil, fmt.Errorf("agyagent: invalid server name %q", spec.Server)
	}
	description := strings.TrimSpace(spec.Description)
	if description == "" {
		return nil, errors.New("agyagent: the agent description is required")
	}
	if strings.ContainsAny(description, "\r\n") {
		return nil, errors.New("agyagent: the agent description must be a single line")
	}
	tools, err := normalizeTools(spec.Tools)
	if err != nil {
		return nil, err
	}
	lines := []string{
		"---",
		"name: " + spec.Name,
		"description: " + strconv.Quote(description),
		"mainAgent: true",
		"subagent: false",
		"tools: []",
		"skills: []",
		"inheritCustomizations: false",
		"excludeDefaultComponents: true",
	}
	// A session-supplied MCP server must not also load a static catalog.
	if spec.Server != "" {
		lines = append(lines, "mcpServers:", "  - name: "+spec.Server)
		if len(tools) == 0 {
			lines = append(lines, "    tools: {}")
		} else {
			lines = append(lines, "    tools:")
			for _, tool := range tools {
				lines = append(lines, "      "+tool+": {eager: true}")
			}
		}
	}
	lines = append(lines, "---", "# "+spec.Name)
	if body := spec.Body.String(); body != "" {
		lines = append(lines, "", body)
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

func normalizeTools(tools []string) ([]string, error) {
	seen := make(map[string]bool, len(tools))
	normalized := make([]string, 0, len(tools))
	for _, tool := range tools {
		if !namePattern.MatchString(tool) {
			return nil, fmt.Errorf("agyagent: invalid tool name %q", tool)
		}
		if seen[tool] {
			continue
		}
		seen[tool] = true
		normalized = append(normalized, tool)
	}
	sort.Strings(normalized)
	return normalized, nil
}

// Install renders the agent definition into the shared agent directory and links
// the agy app data. Concurrent endmin processes share that directory, so the
// symlink replacement and the agent file write happen under an exclusive lock.
func InstallAgyAgent(agentDir, home, account string, spec AgyAgentSpec, runID string) (profile AgyProfile, err error) {
	data, err := RenderAgyAgent(spec)
	if err != nil {
		return AgyProfile{}, err
	}
	if strings.TrimSpace(agentDir) == "" {
		return AgyProfile{}, errors.New("agyagent: the agent directory is required")
	}
	if strings.TrimSpace(home) == "" {
		return AgyProfile{}, errors.New("agyagent: the home directory is required")
	}
	if !runIDPattern.MatchString(runID) {
		return AgyProfile{}, fmt.Errorf("agyagent: invalid run id %q", runID)
	}
	base, err := filepath.Abs(agentDir)
	if err != nil {
		return AgyProfile{}, fmt.Errorf("agyagent: resolve the agent directory: %w", err)
	}
	homeAbs, err := filepath.Abs(home)
	if err != nil {
		return AgyProfile{}, fmt.Errorf("agyagent: resolve the home directory: %w", err)
	}
	err = lockAgyInstall(base, func(geminiDir string) error {
		agentsDir := filepath.Join(geminiDir, "config", "agents", spec.Name)
		logsDir := AgyLogDir(base)
		for _, dir := range []string{agentsDir, logsDir} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return fmt.Errorf("agyagent: create %s: %w", dir, err)
			}
		}
		profile = AgyProfile{
			Name:      spec.Name,
			GeminiDir: geminiDir,
			AgentFile: filepath.Join(agentsDir, "agent.md"),
			LogFile:   filepath.Join(logsDir, "acp-"+runID+".log"),
		}
		slug := strings.TrimSpace(account)
		fallback := ""
		if slug == "" {
			slug = agyAccountDefault
			fallback = filepath.Join(homeAbs, ".gemini", agyAppDirName)
		}
		warnings, err := linkAgyAppData(base, homeAbs, slug, fallback)
		if err != nil {
			return err
		}
		profile.Warnings = warnings
		if err := fileio.WriteAtomic(profile.AgentFile, data, 0o600); err != nil {
			return fmt.Errorf("agyagent: write %s: %w", profile.AgentFile, err)
		}
		installed, err := os.ReadFile(profile.AgentFile)
		if err != nil {
			return fmt.Errorf("agyagent: verify %s: %w", profile.AgentFile, err)
		}
		if !bytes.Equal(installed, data) {
			return fmt.Errorf("agyagent: %s does not match the rendered agent", profile.AgentFile)
		}
		return nil
	})
	if err != nil {
		return AgyProfile{}, err
	}
	return profile, nil
}

func agyGeminiDir(base string) string {
	return filepath.Join(base, agyDataDirName, agyGeminiDirName)
}

func lockAgyInstall(base string, run func(geminiDir string) error) (err error) {
	installDir := filepath.Join(base, agyDataDirName)
	if err := os.MkdirAll(installDir, 0o700); err != nil {
		return fmt.Errorf("agyagent: create %s: %w", installDir, err)
	}
	unlock, err := fileio.Lock(filepath.Join(installDir, agyInstallLock))
	if err != nil {
		return fmt.Errorf("agyagent: lock %s: %w", installDir, err)
	}
	defer basepkg.JoinErr(&err, unlock)
	return run(agyGeminiDir(base))
}

const (
	agyDataDirName    = "agy"
	agyGeminiDirName  = "gemini"
	agyAppDirName     = "antigravity-cli"
	agyInstallLock    = "install.lock"
	agyAccountDefault = "default"
	agyTokenFile      = "antigravity-oauth-token"
)

func AgyAccountDir(agentDir, slug string) string {
	return filepath.Join(agentDir, agyDataDirName, "accounts", slug)
}

func AgyAccountTokenPath(agentDir, slug string) string {
	return filepath.Join(AgyAccountDir(agentDir, slug), agyTokenFile)
}

func linkAgyAppData(base, home, slug, fallback string) ([]string, error) {
	link := filepath.Join(agyGeminiDir(base), agyAppDirName)
	tokenPath := AgyAccountTokenPath(base, slug)
	if _, err := os.Stat(tokenPath); err == nil {
		target, err := prepareAgyAccountData(base, home, slug)
		if err != nil {
			return nil, err
		}
		return linkAppData(link, target)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("agyagent: inspect %s: %w", tokenPath, err)
	}
	if fallback == "" {
		if err := removeAgySymlink(link); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %s has no token at %s", llm.ErrNoKey, slug, tokenPath)
	}
	return linkAppData(link, fallback)
}

func removeAgySymlink(link string) error {
	info, err := os.Lstat(link)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("agyagent: inspect %s: %w", link, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	if err := os.Remove(link); err != nil {
		return fmt.Errorf("agyagent: remove %s: %w", link, err)
	}
	return nil
}

func prepareAgyAccountData(base, home, slug string) (string, error) {
	tokenPath := AgyAccountTokenPath(base, slug)
	data, err := os.ReadFile(tokenPath)
	if err != nil {
		return "", fmt.Errorf("agyagent: read %s: %w", tokenPath, err)
	}
	accountDir := filepath.Join(AgyAccountDir(base, slug), agyAppDirName)
	if err := os.MkdirAll(accountDir, 0o700); err != nil {
		return "", fmt.Errorf("agyagent: create %s: %w", accountDir, err)
	}
	if err := fileio.WriteAtomic(filepath.Join(accountDir, agyTokenFile), data, 0o600); err != nil {
		return "", fmt.Errorf("agyagent: copy %s: %w", tokenPath, err)
	}
	if strings.TrimSpace(home) != "" {
		if err := linkAgyHomeEntries(filepath.Join(home, ".gemini", agyAppDirName), accountDir); err != nil {
			return "", err
		}
	}
	return accountDir, nil
}

func linkAgyHomeEntries(homeDir, accountDir string) error {
	entries, err := os.ReadDir(homeDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("agyagent: read %s: %w", homeDir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == agyTokenFile {
			continue
		}
		target := filepath.Join(homeDir, name)
		link := filepath.Join(accountDir, name)
		info, err := os.Lstat(link)
		switch {
		case err == nil && info.Mode()&os.ModeSymlink != 0:
			current, readErr := os.Readlink(link)
			if readErr != nil {
				return fmt.Errorf("agyagent: read %s: %w", link, readErr)
			}
			if current == target {
				continue
			}
			if err := os.Remove(link); err != nil {
				return fmt.Errorf("agyagent: replace %s: %w", link, err)
			}
			if err := agy.LinkDir(target, link); err != nil {
				return fmt.Errorf("agyagent: link %s: %w", link, err)
			}
		case err == nil:
			continue
		case errors.Is(err, fs.ErrNotExist):
			if err := agy.LinkDir(target, link); err != nil {
				return fmt.Errorf("agyagent: link %s: %w", link, err)
			}
		default:
			return fmt.Errorf("agyagent: inspect %s: %w", link, err)
		}
	}
	return nil
}

// AgyToolSchemaDir is where agy keeps the full schema of each MCP tool it was
// given, one JSON file per tool under a directory named for the server. The
// model reads a tool's schema there before it first calls the tool.
func AgyToolSchemaDir(agentDir string) string {
	return filepath.Join(agyGeminiDir(agentDir), agyAppDirName, "mcp")
}

// AgyStepDir is where agy keeps the output of a session's tool calls when it
// is too long to show the model whole, and points the model at the file.
func AgyStepDir(agentDir, sessionID string) string {
	return filepath.Join(agyGeminiDir(agentDir), agyAppDirName, "brain", sessionID, ".system_generated")
}

func linkAppData(link, target string) ([]string, error) {
	info, err := os.Lstat(link)
	switch {
	case err == nil && info.Mode()&os.ModeSymlink != 0:
		current, readErr := os.Readlink(link)
		if readErr != nil {
			return nil, fmt.Errorf("agyagent: read %s: %w", link, readErr)
		}
		if current != target {
			if err := os.Remove(link); err != nil {
				return nil, fmt.Errorf("agyagent: replace %s: %w", link, err)
			}
			if err := agy.LinkDir(target, link); err != nil {
				return nil, fmt.Errorf("agyagent: link %s: %w", link, err)
			}
		}
	case err == nil:
		return nil, fmt.Errorf("agyagent: %s exists and is not a symlink", link)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("agyagent: inspect %s: %w", link, err)
	default:
		if err := agy.LinkDir(target, link); err != nil {
			return nil, fmt.Errorf("agyagent: link %s: %w", link, err)
		}
	}
	if _, err := os.Stat(target); err != nil {
		return []string{fmt.Sprintf("agyagent: %s is missing; agy may fail to authenticate", target)}, nil
	}
	return nil, nil
}

func AgyFallbackSince(logFile, name string, offset int64) (fell bool, next int64, err error) {
	file, err := os.Open(logFile)
	if err != nil {
		return false, offset, err
	}
	defer basepkg.JoinErr(&err, file.Close)
	info, err := file.Stat()
	if err != nil {
		return false, offset, err
	}
	next = info.Size()
	if offset < 0 || offset > next {
		offset = 0
	}
	if offset == next {
		return false, next, nil
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return false, next, err
	}
	want := fmt.Sprintf("Agent %q not found, falling back to default", name)
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadString('\n')
		if strings.Contains(line, want) {
			return true, next, nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return false, next, nil
			}
			return false, next, err
		}
	}
}

const (
	// antigravityRuntimeKey is the runtime key shared by every antigravity
	// provider. One agy CLI subprocess serves every Antigravity model, so
	// switching models is a session change, not a runtime change.
	antigravityRuntimeKey = specpkg.ProviderAntigravity

	// antigravityProviderName labels the Antigravity runtime in user-facing text.
	antigravityProviderName = specpkg.AgyProviderName

	// defaultAgyCommand is the executable used when neither the backend nor the
	// provider names one.
	defaultAgyCommand = "agy"

	agyModelFlag      = "--model"
	agyEffortFlag     = "--effort"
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
	provider specpkg.Provider
	cfg      specpkg.ModelConfig
	policy   BackendPolicy
	agentDir string
	agyPath  string
	runner   BackendCommandRunner
	accounts llm.AccountSource
	// lookPath answers whether the agy binary is runnable. It is a field so tests
	// can answer without touching the machine.
	lookPath func(string) (string, error)
	// catalogFunc, when set, replaces agy model discovery.
	catalogFunc func(context.Context) ([]specpkg.Model, error)

	// catalog lazily builds the cached agy model listing. It is only used when
	// catalogFunc is nil.
	catalogOnce sync.Once
	catalog     *specpkg.AgyCatalog
}

var _ Backend = (*antigravityBackend)(nil)

// newAntigravityBackend builds the backend for one antigravity provider. runner
// and agyPath may be empty, in which case a real agy subprocess is used.
func newAntigravityBackend(
	name string,
	provider specpkg.Provider,
	cfg specpkg.ModelConfig,
	policy BackendPolicy,
	agentDir string,
	agyPath string,
	runner BackendCommandRunner,
) *antigravityBackend {
	return &antigravityBackend{
		name:     name,
		provider: provider,
		cfg:      cfg,
		policy:   policy,
		agentDir: agentDir,
		agyPath:  agyPath,
		runner:   runner,
	}
}

// Name is the provider name, also the first half of every model key it serves.
func (b *antigravityBackend) Name() string { return b.name }

// Kind is always KindAntigravity: this backend drives the agy CLI.
func (b *antigravityBackend) Kind() BackendKind { return KindAntigravity }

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
func (b *antigravityBackend) Models(ctx context.Context) ([]specpkg.Model, error) {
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
	b.catalogOnce.Do(func() { b.catalog = specpkg.NewAgyCatalog(agyCatalogRunner{backend: b}) })
	models, err := b.catalog.Models(ctx)
	if err != nil {
		return nil, err
	}
	return b.stamp(models), nil
}

// stamp makes every model record belong to this provider, naming it when the
// source left the name empty.
func (b *antigravityBackend) stamp(models []specpkg.Model) []specpkg.Model {
	out := make([]specpkg.Model, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, model := range models {
		id := strings.TrimSpace(model.ID)
		if id == "" || specpkg.IsPattern(id) || seen[id] {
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
	if specpkg.IsPattern(modelID) {
		return false, "model " + modelID + " is a pattern, not a model"
	}
	if _, err := b.lookup(); err != nil {
		return false, fmt.Sprintf("the %s CLI is not installed: %v", b.command(), err)
	}
	return true, ""
}

// PrepareRuntime describes the agy runtime. When the run has an id, a fresh
// agent profile is installed so the subprocess loads endmin's agent definition.
func (b *antigravityBackend) PrepareRuntime(ctx context.Context, env RuntimeEnv) (RuntimeSpec, error) {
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
		ExpectVersion: VerifiedAgyVersion,
		ProviderName:  providerName,
	}
	if strings.TrimSpace(env.RunID) == "" {
		return spec, nil
	}
	chosen := strings.TrimSpace(env.Account)
	if chosen == "" {
		chosen = llm.AccountFor(ctx, b.name)
	}
	var profile AgyProfile
	release, err := b.withAgyAccount(ctx, env.AgentDir, chosen, agyAcquireImmediate, func(_, slug string) error {
		installed, installErr := InstallAgyAgent(env.AgentDir, env.Home, slug, env.AgentSpec, env.RunID)
		if installErr != nil {
			return installErr
		}
		profile = installed
		return nil
	})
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
		defer release()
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
	if base, effort := specpkg.SplitEffort(req.Model); effort != "" {
		req.Model, req.Effort = base, effort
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
		ctx, cancel = basepkg.WithPatience(ctx, req.Timeout)
		defer cancel()
	}
	prompt = req.Gate.ToModel(ctx, modelio.Input{Source: "the task for a worker", Text: prompt})
	stdin := req.Gate.ToModel(ctx, modelio.Input{Source: "the task for a worker", Text: req.Stdin})
	runner := b.runner
	if runner == nil {
		runner = agyExecRunner{}
	}
	req.Effort = b.effortFor(ctx, model, req.Effort)
	release, err := b.withAgyAccount(ctx, b.agentDir, llm.AccountFor(ctx, b.name), agyAcquireBlocking, func(base, slug string) error {
		if base == "" || slug == "" {
			return nil
		}
		return pinAgyAccount(base, slug)
	})
	if err != nil {
		return WorkerResult{Model: model}, fmt.Errorf("backend: %s: %w", b.name, err)
	}
	defer release()
	stdout, stderr, err := runner.Run(ctx, b.command(), b.workerArgs(req, model, prompt), req.Cwd, stdin)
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

type AgyAccountInUseError struct {
	Held      string
	Requested string
}

func (e *AgyAccountInUseError) Error() string {
	return fmt.Sprintf("antigravity account %q is in use by another session; it frees when that run ends, so %q cannot start now", e.Held, e.Requested)
}

type agyAcquire int

const (
	agyAcquireBlocking agyAcquire = iota
	agyAcquireImmediate
)

type agyLinkGuard struct {
	mu      sync.Mutex
	linked  string
	active  int
	changed chan struct{}
}

var agyLinkGuards = struct {
	sync.Mutex
	byBase map[string]*agyLinkGuard
}{byBase: make(map[string]*agyLinkGuard)}

func agyGuardFor(base string) *agyLinkGuard {
	agyLinkGuards.Lock()
	defer agyLinkGuards.Unlock()
	guard, ok := agyLinkGuards.byBase[base]
	if !ok {
		guard = &agyLinkGuard{changed: make(chan struct{})}
		agyLinkGuards.byBase[base] = guard
	}
	return guard
}

func (g *agyLinkGuard) tryAcquire(slug string, pin func() error) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.take(slug, pin)
}

func (g *agyLinkGuard) take(slug string, pin func() error) (string, error) {
	if g.active == 0 || g.linked == slug {
		if err := pin(); err != nil {
			return "", err
		}
		g.linked = slug
		g.active++
		return "", nil
	}
	return g.linked, nil
}

func (g *agyLinkGuard) acquire(ctx context.Context, slug string, pin func() error) error {
	for {
		g.mu.Lock()
		held, err := g.take(slug, pin)
		if err != nil || held == "" {
			g.mu.Unlock()
			return err
		}
		changed := g.changed
		g.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (g *agyLinkGuard) release() {
	g.mu.Lock()
	g.active--
	if g.active == 0 {
		close(g.changed)
		g.changed = make(chan struct{})
	}
	g.mu.Unlock()
}

func pinAgyAccount(base, slug string) error {
	return lockAgyInstall(base, func(geminiDir string) error {
		if err := os.MkdirAll(geminiDir, 0o700); err != nil {
			return fmt.Errorf("agyagent: create %s: %w", geminiDir, err)
		}
		_, err := linkAgyAppData(base, "", slug, "")
		return err
	})
}

func (b *antigravityBackend) resolveAccount(chosen string) (string, error) {
	chosen = strings.TrimSpace(chosen)
	if b.accounts != nil {
		accounts, err := b.accounts.Accounts(b.name)
		if err != nil {
			return "", fmt.Errorf("list the accounts: %w", err)
		}
		def := ""
		matched := false
		for _, account := range accounts {
			account = strings.TrimSpace(account)
			if account == "" {
				continue
			}
			if def == "" {
				def = account
			}
			if chosen != "" && account == chosen {
				matched = true
			}
		}
		if def != "" {
			if matched {
				return chosen, nil
			}
			return def, nil
		}
	}
	return chosen, nil
}

func (b *antigravityBackend) withAgyAccount(ctx context.Context, agentDir, chosen string, mode agyAcquire, pin func(base, slug string) error) (func(), error) {
	slug, err := b.resolveAccount(chosen)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(agentDir) == "" {
		if err := pin("", slug); err != nil {
			return nil, err
		}
		return func() {}, nil
	}
	base, err := filepath.Abs(agentDir)
	if err != nil {
		return nil, fmt.Errorf("resolve the agent directory: %w", err)
	}
	if ctx == nil {
		return nil, fmt.Errorf("backend: %s: nil context", b.name)
	}
	key := slug
	if key == "" {
		key = agyAccountDefault
	}
	guard := agyGuardFor(base)
	pinFn := func() error { return pin(base, slug) }
	if mode == agyAcquireBlocking {
		if err := guard.acquire(ctx, key, pinFn); err != nil {
			return nil, err
		}
		return guard.release, nil
	}
	held, err := guard.tryAcquire(key, pinFn)
	if err != nil {
		return nil, err
	}
	if held != "" {
		return nil, &AgyAccountInUseError{Held: held, Requested: key}
	}
	return guard.release, nil
}

// effortFor is the level agy accepts for model: none for an effort variant
// such as gemini-4-neon-high, which agy refuses beside --effort, and otherwise
// the nearest level the model lists.
func (b *antigravityBackend) effortFor(ctx context.Context, model, want string) string {
	if want == "" {
		return ""
	}
	if _, effort := specpkg.SplitAgyEffort(model); effort != "" {
		return ""
	}
	models, err := b.Models(ctx)
	if err != nil {
		return ""
	}
	for _, m := range models {
		if m.ID == model {
			return specpkg.EffortFor(m.Efforts, want)
		}
	}
	return ""
}

// workerArgs renders the agy argv for one worker turn. The model leads so the
// remaining flags can grow without changing how a model is addressed.
func (b *antigravityBackend) workerArgs(req WorkerRequest, model, prompt string) []string {
	args := make([]string, 0, 14+2*len(req.AddDirs)+len(b.provider.Args))
	args = append(args, agyModelFlag, model)
	if req.Effort != "" {
		args = append(args, agyEffortFlag, req.Effort)
	}
	args = append(args, specpkg.AgyArgs()...)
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
func (r agyCatalogRunner) RunCommand(ctx context.Context, _ string, args []string) (specpkg.CommandOutput, error) {
	runner := r.backend.runner
	if runner == nil {
		runner = agyExecRunner{}
	}
	stdout, stderr, err := runner.Run(ctx, r.backend.command(), args, "", "")
	out := specpkg.CommandOutput{Stdout: stdout, Stderr: stderr}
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

var _ QuotaSource = (*antigravityBackend)(nil)

// agyGroupModelsPrefix introduces the model list in a group description.
const agyGroupModelsPrefix = "Models within this group:"

// Quota asks agy for the account's quota, the data behind its usage command.
func (b *antigravityBackend) Quota(ctx context.Context) ([]QuotaGroup, error) {
	if ok, why := b.allowed(); !ok {
		return nil, fmt.Errorf("backend: %s: %s", b.name, why)
	}
	release, err := b.withAgyAccount(ctx, b.agentDir, llm.AccountFor(ctx, b.name), agyAcquireBlocking, func(base, slug string) error {
		if base == "" || slug == "" {
			return nil
		}
		return pinAgyAccount(base, slug)
	})
	if err != nil {
		return nil, fmt.Errorf("backend: %s: %w", b.name, err)
	}
	defer release()
	out, err := agyCatalogRunner{backend: b}.RunCommand(ctx, "", specpkg.AgyArgs("usage", "--json"))
	if err != nil {
		return nil, fmt.Errorf("backend: %s: agy usage: %w", b.name, err)
	}
	return parseAgyQuota([]byte(out.Stdout))
}

func parseAgyQuota(data []byte) ([]QuotaGroup, error) {
	var report struct {
		Command struct {
			Data struct {
				Groups []struct {
					Name        string        `json:"name"`
					Description string        `json:"description"`
					Buckets     []QuotaBucket `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, fmt.Errorf("agy usage: %w", err)
	}
	groups := make([]QuotaGroup, 0, len(report.Command.Data.Groups))
	for _, group := range report.Command.Data.Groups {
		var models []string
		if _, list, ok := strings.Cut(group.Description, agyGroupModelsPrefix); ok {
			for _, name := range strings.Split(list, ",") {
				if name = strings.TrimSpace(name); name != "" {
					models = append(models, name)
				}
			}
		}
		groups = append(groups, QuotaGroup{Name: group.Name, Models: models, Kind: PlanSubscription, Buckets: group.Buckets})
	}
	return groups, nil
}

// QuotaFor finds the group a model id draws from: a group listing the model's
// name first, then a group whose own name names the model's family.
func QuotaFor(groups []QuotaGroup, modelID string) (QuotaGroup, bool) {
	// A provider with one plan-wide pool, like Ollama Cloud, lists no models.
	if len(groups) == 1 && len(groups[0].Models) == 0 {
		return groups[0], true
	}
	id := quotaSlug(modelID)
	for _, group := range groups {
		for _, name := range group.Models {
			if slug := quotaSlug(name); slug != "" && strings.Contains(id, slug) {
				return group, true
			}
		}
	}
	for _, group := range groups {
		for _, word := range strings.Fields(strings.ToLower(group.Name)) {
			if word != "models" && word != "and" && strings.Contains(id, quotaSlug(word)) {
				return group, true
			}
		}
	}
	return QuotaGroup{}, false
}

// quotaSlug lowercases a name and joins its words with dashes, the shape agy
// gives its model ids: "Claude Opus 5.5" becomes "claude-opus-5-5".
func quotaSlug(name string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), "-")
}

// AgyLogDir is where the agy processes of sessions write their logs.
func AgyLogDir(agentDir string) string { return filepath.Join(agentDir, agyDataDirName, "logs") }

var agySessionID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// AgyConversationGone says whether agy has no conversation for the session.
func AgyConversationGone(agentDir, sessionID string) bool {
	if !agySessionID.MatchString(sessionID) {
		return true
	}
	_, err := os.Stat(filepath.Join(agyGeminiDir(agentDir), agyAppDirName, "conversations", sessionID+".db"))
	return errors.Is(err, fs.ErrNotExist)
}

// AgyConversationUnchanged says whether agy has a conversation for the session
// and wrote nothing to it after the given time.
func AgyConversationUnchanged(agentDir, sessionID string, after time.Time) bool {
	if !agySessionID.MatchString(sessionID) {
		return false
	}
	path := filepath.Join(agyGeminiDir(agentDir), agyAppDirName, "conversations", sessionID+".db")
	info, err := os.Stat(path)
	if err != nil || info.ModTime().After(after) {
		return false
	}
	// What is still in the write-ahead log is not in the file yet.
	wal, err := os.Stat(path + "-wal")
	return err != nil || wal.Size() == 0
}
