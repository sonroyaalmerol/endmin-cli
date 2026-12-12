package core

import (
	"maps"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
)

type runDefaults struct {
	model             string
	effort            string
	addDirs           []string
	permissionTimeout time.Duration
	cancelGrace       time.Duration
}

type settingValues struct {
	effort            string
	addDirs           []string
	permissionTimeout time.Duration
	cancelGrace       time.Duration
}

func resolveRunDefaults(task Task, opt options, values settingValues) runDefaults {
	return runDefaults{
		model:             firstNonEmpty(task.Model, opt.model),
		effort:            firstNonEmpty(task.Effort, opt.effort, values.effort),
		addDirs:           pathguard.NormalizeDirs(opt.addDirs, values.addDirs, task.AddDirs),
		permissionTimeout: firstDuration(opt.permissionTimeout, values.permissionTimeout, agent.DefaultPermissionTimeout),
		cancelGrace:       firstDuration(opt.cancelGrace, values.cancelGrace, agent.DefaultCancelGrace),
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func firstDuration(values ...time.Duration) time.Duration {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func (c *Core) settingValues() settingValues {
	if c.opts.settings == nil {
		return settingValues{}
	}
	return settingValues{
		effort:            c.settingString("default.effort"),
		addDirs:           c.settingList("add_dirs"),
		permissionTimeout: c.settingDuration("permission.timeout"),
		cancelGrace:       c.settingDuration("cancel.grace"),
	}
}

func (c *Core) settingString(key string) string {
	value, err := c.opts.settings.String(key)
	if err != nil {
		c.opts.logger.Warn("core: read setting", "key", key, "error", err)
		return ""
	}
	return value
}

func (c *Core) settingDuration(key string) time.Duration {
	value, err := c.opts.settings.Duration(key)
	if err != nil {
		c.opts.logger.Warn("core: read setting", "key", key, "error", err)
		return 0
	}
	return value
}

func (c *Core) settingList(key string) []string {
	value, err := c.opts.settings.List(key)
	if err != nil {
		c.opts.logger.Warn("core: read setting", "key", key, "error", err)
		return nil
	}
	return value
}

func (c *Core) modelConfig() (modelconfig.Config, error) {
	cfg, err := c.opts.settings.ModelConfig()
	if err != nil {
		return modelconfig.Config{}, err
	}
	if legacy := strings.TrimSpace(c.settingString("default.model")); legacy != "" {
		cfg.Roles = prependPrimary(cfg.Roles, legacy)
	}
	return cfg, nil
}

func (c *Core) modelConfigLoader() func() (modelconfig.Config, error) {
	if c.opts.settings == nil {
		return nil
	}
	return c.modelConfig
}

func prependPrimary(roles map[role.Role][]string, model string) map[role.Role][]string {
	roles = maps.Clone(roles)
	if roles == nil {
		roles = make(map[role.Role][]string)
	}
	out := make([]string, 0, len(roles[role.Primary])+1)
	seen := make(map[string]bool, len(roles[role.Primary])+1)
	for _, key := range append([]string{model}, roles[role.Primary]...) {
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	roles[role.Primary] = out
	return roles
}
