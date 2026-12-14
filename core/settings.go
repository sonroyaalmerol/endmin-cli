package core

import (
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

type runDefaults struct {
	model             string
	effort            string
	addDirs           []string
	permissionTimeout time.Duration
	cancelGrace       time.Duration
	steeringMode      string
	followUpMode      string
	workflowType      string
}

type settingValues struct {
	effort            string
	addDirs           []string
	permissionTimeout time.Duration
	cancelGrace       time.Duration
	steeringMode      string
	followUpMode      string
	workflowType      string
}

func resolveRunDefaults(task Task, opt options, values settingValues) runDefaults {
	return runDefaults{
		model:             firstNonEmpty(task.Model, opt.model),
		effort:            firstNonEmpty(task.Effort, opt.effort, values.effort),
		addDirs:           pathguard.NormalizeDirs(opt.addDirs, values.addDirs, task.AddDirs),
		permissionTimeout: firstDuration(opt.permissionTimeout, values.permissionTimeout, agent.DefaultPermissionTimeout),
		cancelGrace:       firstDuration(opt.cancelGrace, values.cancelGrace, agent.DefaultCancelGrace),
		steeringMode:      values.steeringMode,
		followUpMode:      values.followUpMode,
		workflowType:      resolveWorkflowType(task, values.workflowType),
	}
}

func resolveWorkflowType(task Task, setting string) string {
	if task.WorkflowType != "" {
		return workflow.NormalizeType(task.WorkflowType)
	}
	if task.Resume != nil {
		return workflow.NormalizeType(task.Resume.WorkflowType)
	}
	return workflow.NormalizeType(setting)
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
		steeringMode:      c.settingString("queue.steeringMode"),
		followUpMode:      c.settingString("queue.followUpMode"),
		workflowType:      c.settingString("default.workflow"),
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
	return c.opts.settings.ModelConfig()
}

func (c *Core) modelConfigLoader() func() (modelconfig.Config, error) {
	if c.opts.settings == nil {
		return nil
	}
	return c.modelConfig
}
