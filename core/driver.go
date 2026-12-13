package core

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/apiagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

type Driver interface {
	Name() string
	Prepare(ctx context.Context, env DriverEnv) (DriverConfig, error)
}

type DriverEnv struct {
	RunID        string
	AgentDir     string
	Home         string
	Cwd          string
	AddDirs      []string
	Model        string
	Logger       *slog.Logger
	Doer         workflow.Doer
	ModelConfig  func() (modelconfig.Config, error)
	Secrets      llm.SecretSource
	Companion    bool
	AgyAvailable bool
}

type DriverConfig struct {
	Path          string
	Args          []string
	RawArgs       bool
	Env           []string
	Starter       acp.Starter
	Agent         string
	GeminiDir     string
	LogFile       string
	ExpectVersion string
	ProviderName  string
	profile       *agyagent.Profile
}

type agyDriver struct {
	path string
}

func AgyDriver(path string) Driver {
	return agyDriver{path: path}
}

func (d agyDriver) Name() string {
	return "agy"
}

func (d agyDriver) Prepare(_ context.Context, env DriverEnv) (DriverConfig, error) {
	cfg := DriverConfig{
		Path:          d.path,
		ExpectVersion: agent.VerifiedAgyVersion,
		ProviderName:  workflow.ProviderName,
	}
	if env.RunID == "" {
		return cfg, nil
	}
	profile, err := agyagent.Install(env.AgentDir, env.Home, workflow.AgentSpec(), env.RunID)
	if err != nil {
		return DriverConfig{}, err
	}
	if env.Logger != nil {
		for _, warning := range profile.Warnings {
			env.Logger.Warn("core: agent profile", "warning", warning)
		}
	}
	cfg.Agent = profile.Name
	cfg.GeminiDir = profile.GeminiDir
	cfg.LogFile = profile.LogFile
	cfg.profile = &profile
	return cfg, nil
}

type acpDriver struct {
	path string
	args []string
}

func ACPDriver(path string, args ...string) Driver {
	return acpDriver{path: path, args: args}
}

func (d acpDriver) Name() string {
	return "acp"
}

func (d acpDriver) Prepare(_ context.Context, _ DriverEnv) (DriverConfig, error) {
	if strings.TrimSpace(d.path) == "" {
		return DriverConfig{}, ErrDriverCommand
	}
	return DriverConfig{
		Path:         d.path,
		Args:         append([]string(nil), d.args...),
		RawArgs:      true,
		ProviderName: "ACP",
	}, nil
}

type APIOptions struct {
	Models   []string
	Default  string
	MaxTurns int
}

type apiDriver struct {
	opts APIOptions
}

func APIDriver(opts APIOptions) Driver {
	return apiDriver{opts: opts}
}

func (d apiDriver) Name() string {
	return "api"
}

func loadModelConfig(env DriverEnv) (modelconfig.Config, error) {
	if env.ModelConfig != nil {
		cfg, err := env.ModelConfig()
		if err != nil {
			return modelconfig.Config{}, err
		}
		return cfg, nil
	}
	return modelconfig.Load(env.AgentDir, nil)
}

func (d apiDriver) Prepare(ctx context.Context, env DriverEnv) (DriverConfig, error) {
	cfg, err := loadModelConfig(env)
	if err != nil {
		return DriverConfig{}, err
	}
	pin := strings.TrimSpace(env.Model)
	models := slices.Clone(d.opts.Models)
	if len(models) == 0 {
		models = modelUnion(cfg, pin)
	} else if pin != "" && !slices.Contains(models, pin) {
		models = append([]string{pin}, models...)
	}
	if len(models) == 0 {
		return DriverConfig{}, ErrNoPrimaryModel
	}
	keys := llm.KeyResolver{Providers: cfg.Providers, AgentDir: env.AgentDir, Secrets: env.Secrets}
	if len(d.opts.Models) == 0 && env.RunID != "" && !env.Companion {
		if err := preflightStages(ctx, cfg, pin, inventory.APIRunnable(ctx, cfg, keys), env.AgyAvailable); err != nil {
			return DriverConfig{}, err
		}
	}
	defaultModel := pin
	if defaultModel != "" {
		if !slices.Contains(models, defaultModel) {
			models = append([]string{defaultModel}, models...)
		}
	} else if d.opts.Default != "" {
		defaultModel = d.opts.Default
	} else {
		defaultModel = models[0]
	}
	client := llm.NewClient(cfg, keys, env.Doer)
	return DriverConfig{
		Path: "endmin-api",
		Starter: apiagent.Starter(apiagent.Options{
			Client:        client,
			Models:        models,
			Default:       defaultModel,
			MaxTurns:      d.opts.MaxTurns,
			Logger:        env.Logger,
			ContextWindow: cfg.ContextWindowFor,
		}),
		ProviderName: "API",
	}, nil
}

func modelUnion(cfg modelconfig.Config, pin string) []string {
	keys := make([]string, 0, len(cfg.Stages)*2+len(cfg.Roles))
	if pin != "" {
		keys = append(keys, pin)
	}
	stages := make([]string, 0, len(cfg.Stages))
	for stage := range cfg.Stages {
		stages = append(stages, stage)
	}
	slices.Sort(stages)
	for _, stage := range stages {
		keys = append(keys, cfg.Stages[stage]...)
	}
	for _, r := range role.All {
		keys = append(keys, cfg.Chain(r)...)
	}
	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		if key == "" || seen[key] || modelconfig.IsAntigravity(key) || modelconfig.IsPattern(key) {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

func preflightStages(ctx context.Context, cfg modelconfig.Config, pin string, runnable failover.Runnable, agy bool) error {
	for _, stage := range []string{
		modelconfig.StageResearch,
		modelconfig.StageDesign,
		modelconfig.StagePlan,
		modelconfig.StageExecute,
	} {
		list := pinList(pin, cfg.StageList(stage))
		if len(list) == 0 {
			return &ErrStageModel{Stage: stage}
		}
		attempts := make([]failover.Attempt, 0, len(list))
		usable := false
		for _, model := range list {
			if modelconfig.IsPattern(model) {
				continue
			}
			if modelconfig.IsAntigravity(model) {
				if !agy {
					continue
				}
				usable = true
				break
			}
			if ok, reason := runnable(model); ok {
				usable = true
				break
			} else {
				attempts = append(attempts, failover.Attempt{Model: model, Reason: reason})
			}
		}
		if !usable {
			return &ErrStageModel{Stage: stage, Attempts: attempts}
		}
	}
	return nil
}

func pinList(pin string, list []string) []string {
	out := make([]string, 0, len(list)+1)
	seen := make(map[string]bool, len(list)+1)
	for _, model := range append([]string{pin}, list...) {
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		out = append(out, model)
	}
	return out
}
