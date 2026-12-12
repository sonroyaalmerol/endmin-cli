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
	RunID       string
	AgentDir    string
	Home        string
	Cwd         string
	AddDirs     []string
	Model       string
	Logger      *slog.Logger
	Doer        workflow.Doer
	ModelConfig func() (modelconfig.Config, error)
	Secrets     llm.SecretSource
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

func (d apiDriver) Prepare(_ context.Context, env DriverEnv) (DriverConfig, error) {
	cfg, err := loadModelConfig(env)
	if err != nil {
		return DriverConfig{}, err
	}
	models := slices.Clone(d.opts.Models)
	if len(models) == 0 {
		for _, key := range cfg.Chain(role.Primary) {
			if !modelconfig.IsAntigravity(key) && !modelconfig.IsPattern(key) {
				models = append(models, key)
			}
		}
	}
	model := strings.TrimSpace(env.Model)
	if len(models) == 0 && model != "" {
		models = []string{model}
	}
	if len(models) == 0 {
		return DriverConfig{}, ErrNoPrimaryModel
	}
	defaultModel := model
	if defaultModel != "" {
		if !slices.Contains(models, defaultModel) {
			models = append([]string{defaultModel}, models...)
		}
	} else if d.opts.Default != "" {
		defaultModel = d.opts.Default
	} else {
		defaultModel = models[0]
	}
	keys := llm.KeyResolver{Providers: cfg.Providers, AgentDir: env.AgentDir, Secrets: env.Secrets}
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
