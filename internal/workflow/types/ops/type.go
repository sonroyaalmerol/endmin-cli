// Package ops is the ops workflow: operating live systems, this machine or
// hosts reached over ssh, with Kubernetes, containers, services and
// networks. It has no stages. The model assesses with read-only tools whose
// commands a strict check vets, and makes changes only through a change
// plan the user approves and the harness applies, checking every step.
// Secrets never reach the model: it asks for them by name and writes
// placeholders, and ssh and sudo passwords are handled by the executor.
//
// The type only puts reusable pieces together: toolkit for the driver,
// remote for running commands on targets, opstools for the read-only tools
// and changeplan for changes. Another workflow can offer any of them.
package ops

import (
	_ "embed"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/delegate"

	"github.com/sonroyaalmerol/endmin-cli/internal/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/changeplan"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name identifies the ops workflow in settings and run state.
const Name = "ops"

// prompt is the system prompt of every ops session.
//
//go:embed prompt.md
var prompt string

// blocked are the agent's own tools an ops session refuses: commands and
// file changes go through the ops tools, where they are vetted and logged.
var blocked = map[string]string{
	"bash":  "The ops workflow runs commands through ops_exec, which vets them, or change_plan for changes; use those.",
	"write": "The ops workflow changes files only through an approved change_plan step.",
	"edit":  "The ops workflow changes files only through an approved change_plan step.",
}

// WorkerName is the tool the primary model hands tasks to the worker with.
const WorkerName = "ops_worker"

// workerPrompt is the system prompt of the ops worker.
//
//go:embed worker.md
var workerPrompt string

const (
	workerMaxTurns = 60
	workerDeadline = 45 * time.Minute
)

// Type is the ops workflow as the host sees it.
func Type() adapter.Type {
	return adapter.Type{
		Name:        Name,
		Title:       "Ops",
		Description: "Operating live systems: inspecting and changing servers, containers, Kubernetes clusters, networks and cloud services over ssh, kubectl and similar tools.",
		Prompt:      prompt,
		Describe: func(models spec.ModelConfig) adapter.Description {
			return toolkit.Describe(build(nil, adapter.Deps{Models: models}).primary)
		},
		Tools: allToolNames(),
		New:   New,
	}
}

// New builds the driver of one ops session.
func New(deps adapter.Deps) (adapter.Driver, error) {
	runner := deps.Runner
	if runner == nil {
		runner = execrun.Runner{Env: deps.Env}
	}
	executor := &remote.Executor{Runner: runner, Vault: deps.Vault, ToModel: deps.ToModel}
	if self, err := os.Executable(); err == nil {
		executor.Askpass = []string{self}
	}
	if deps.AgentDir != "" {
		executor.ControlDir = filepath.Join(deps.AgentDir, "ssh")
	}
	options := toolkit.Options{Blocked: blocked}
	if deps.Host != nil {
		executor.Approver = deps.Host
	}
	if deps.Vault != nil {
		options.Redact = deps.Vault.Redact
	}
	return toolkit.NewDriver(build(executor, deps).primary, options)
}

// toolSets are the tools of the primary model and of its worker.
type toolSets struct {
	primary []toolkit.Tool
	worker  []toolkit.Tool
}

// build puts the session's tools together. With a worker model, the primary
// model keeps only what judgement needs, delegation, targets, manuals,
// plans and secrets, and the worker gets every read tool and a change_plan
// that refuses extremely risky plans. Without one, the primary model gets
// the worker's tools itself.
func build(executor *remote.Executor, deps adapter.Deps) toolSets {
	sshConfig := ""
	if home, err := os.UserHomeDir(); err == nil {
		sshConfig = filepath.Join(home, ".ssh", "config")
	}
	kit := opstools.New(opstools.Deps{Exec: executor, SSHConfig: sshConfig})
	plans := changeplan.Deps{Exec: executor, Consulted: kit.Consulted}
	if deps.AgentDir != "" {
		plans.AuditDir = filepath.Join(deps.AgentDir, "ops-logs")
	}
	if deps.Host != nil {
		plans.Approver = deps.Host
	}
	secrets := toolkit.SecretRequest(deps.Vault)
	reads := kit.Tools()

	workers := delegate.Models(deps.Models, spec.Implementer)
	if len(workers) == 0 {
		return toolSets{primary: append(slices.Clone(reads), changeplan.Tool(plans), secrets)}
	}
	gated := plans
	gated.Gate = changeplan.WorkerGate
	worker := append(slices.Clone(reads), changeplan.Tool(gated), secrets)

	workspace := os.TempDir()
	if deps.Host != nil && deps.Host.Cwd() != "" {
		workspace = deps.Host.Cwd()
	}
	var client *llm.Client
	if executor != nil {
		client = llm.NewClient(deps.Models, llm.KeyResolver{Providers: deps.Models.Providers, AgentDir: deps.AgentDir, Secrets: deps.Secrets}, deps.Doer, deps.ToModel)
	}
	delegation := delegate.Tool(delegate.Config{
		Spec: adapter.ToolSpec{
			Name:  WorkerName,
			Label: "Hand a task to the ops worker",
			Description: "Hand an ops task to the worker model, which is much cheaper than you: it investigates with the read-only tools, " +
				"reads manuals, and proposes and applies change plans the user approves. It cannot propose extremely risky plans; " +
				"those come back to you with its evidence. Give it the whole task in one message; it reports Findings, Changes and Next.",
		},
		Client:       client,
		Models:       workers,
		SystemPrompt: workerPrompt,
		Tools:        worker,
		Stage:        spec.StageOperate,
		Workspace:    workspace,
		MaxTurns:     workerMaxTurns,
		Deadline:     workerDeadline,
	})
	byName := map[string]toolkit.Tool{}
	for _, tool := range reads {
		byName[tool.Spec.Name] = tool
	}
	return toolSets{
		primary: []toolkit.Tool{delegation, byName[opstools.TargetsName], byName[opstools.ManualName], changeplan.Tool(plans), secrets},
		worker:  worker,
	}
}

// allToolNames are every tool an ops session may offer, with or without a
// worker, for the host to serve.
func allToolNames() []string {
	names := toolkit.Names(build(nil, adapter.Deps{}).primary)
	return append(names, WorkerName)
}
