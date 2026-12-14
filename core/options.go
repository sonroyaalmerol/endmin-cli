package core

import (
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

type options struct {
	agyPath            string
	agentDir           string
	home               string
	bridge             workflow.BridgeCommand
	policy             agent.PermissionPolicy
	logger             *slog.Logger
	extensions         []Extension
	permissionTimeout  time.Duration
	cancelGrace        time.Duration
	model              string
	effort             string
	addDirs            []string
	settings           *settings.Store
	fileSystem         bool
	withoutScratch     bool
	withoutAntigravity bool
	withoutACP         bool
	extraProviders     map[string]modelconfig.Provider
	homeSet            bool
	env                []string
	envSet             bool
	starter            acp.Starter
	runner             workflow.Runner
	doer               workflow.Doer
}

type Option func(*options)

func WithAgyPath(path string) Option {
	return func(o *options) { o.agyPath = path }
}

func WithAgentDir(dir string) Option {
	return func(o *options) { o.agentDir = dir }
}

func WithHome(home string) Option {
	return func(o *options) {
		if strings.TrimSpace(home) == "" {
			return
		}
		o.home = home
		o.homeSet = true
	}
}

func WithEnv(env []string) Option {
	return func(o *options) {
		o.env = slices.Clone(env)
		if o.env == nil {
			o.env = []string{}
		}
		o.envSet = true
	}
}

func WithBridgeCommand(command workflow.BridgeCommand) Option {
	return func(o *options) { o.bridge = command }
}

func WithPolicy(policy agent.PermissionPolicy) Option {
	return func(o *options) { o.policy = policy }
}

func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

func WithExtension(ext Extension) Option {
	return func(o *options) {
		if ext != nil {
			o.extensions = append(o.extensions, ext)
		}
	}
}

func WithPermissionTimeout(timeout time.Duration) Option {
	return func(o *options) {
		if timeout > 0 {
			o.permissionTimeout = timeout
		}
	}
}

func WithCancelGrace(grace time.Duration) Option {
	return func(o *options) {
		if grace > 0 {
			o.cancelGrace = grace
		}
	}
}

func WithModel(model string) Option {
	return func(o *options) { o.model = model }
}

func WithEffort(effort string) Option {
	return func(o *options) { o.effort = effort }
}

func WithSettings(store *settings.Store) Option {
	return func(o *options) {
		if store != nil {
			o.settings = store
		}
	}
}

func WithAddDirs(dirs ...string) Option {
	return func(o *options) { o.addDirs = append(o.addDirs, dirs...) }
}

func WithFileSystem(enabled bool) Option {
	return func(o *options) { o.fileSystem = enabled }
}

func WithoutScratch() Option {
	return func(o *options) { o.withoutScratch = true }
}

func WithoutAntigravity() Option {
	return func(o *options) { o.withoutAntigravity = true }
}

// WithoutACP hides and refuses every acp provider, including the ones registered
// from the command line. It exists so a deployment can keep tenants away from
// arbitrary agent subprocesses.
func WithoutACP() Option {
	return func(o *options) { o.withoutACP = true }
}

// WithProvider registers one more provider for this Core only, which is how the
// CLI turns --acp-command and --acp-arg into an ACP provider without writing the
// agent into the persisted model configuration. Providers named here win over the
// ones loaded from settings.
func WithProvider(name string, p modelconfig.Provider) Option {
	return func(o *options) {
		if strings.TrimSpace(name) == "" {
			return
		}
		if o.extraProviders == nil {
			o.extraProviders = make(map[string]modelconfig.Provider, 1)
		}
		o.extraProviders[name] = p
	}
}

func WithStarter(starter acp.Starter) Option {
	return func(o *options) { o.starter = starter }
}

func WithRunner(runner workflow.Runner) Option {
	return func(o *options) { o.runner = runner }
}

func WithDoer(doer workflow.Doer) Option {
	return func(o *options) { o.doer = doer }
}
