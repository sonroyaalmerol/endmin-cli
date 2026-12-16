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
	"context"
	_ "embed"
	"os"
	"path/filepath"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/changeplan"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/gitops"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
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

// Type is the ops workflow as the host sees it.
func Type() adapter.Type {
	return adapter.Type{
		Name:        Name,
		Title:       "Ops",
		Description: "Operating live systems: inspecting and changing servers, containers, Kubernetes clusters, networks and cloud services over ssh, kubectl and similar tools, including changing their desired state in Git: GitOps repositories, Kubernetes manifests, Helm values and kustomizations that Argo CD or Flux apply.",
		Prompt:      prompt,
		Describe: func(models spec.ModelConfig) adapter.Description {
			return toolkit.Describe(build(nil, adapter.Deps{Models: models}, nil))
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
	monitor := worker.NewMonitor(deps.Host, deps.AgentDir).Guided(deps.Guide, Name)
	options := toolkit.Options{Blocked: blocked, Commands: []toolkit.Command{{
		Spec: worker.LogsCommandSpec,
		Run:  func(ctx context.Context, _ string) error { return monitor.BrowseLogs(ctx) },
	}}}
	if deps.Host != nil {
		executor.Approver = deps.Host
	}
	if deps.Vault != nil {
		options.Redact = deps.Vault.Redact
	}
	return toolkit.NewDriver(build(executor, deps, monitor), options)
}

// build puts the primary model's tools together. With a worker model it keeps
// only what judgement needs: delegation, targets, manuals, waiting, plans and
// secrets.
// The workers get every read tool and a change_plan that refuses extremely
// risky plans. Where some platform has no worker, the primary model has the
// read tools as well.
func build(executor *remote.Executor, deps adapter.Deps, monitor *worker.Monitor) []toolkit.Tool {
	sshConfig := ""
	if home, err := os.UserHomeDir(); err == nil {
		sshConfig = filepath.Join(home, ".ssh", "config")
	}
	kit := opstools.New(opstools.Deps{Exec: executor, SSHConfig: sshConfig, Cache: filepath.Join(checkoutRoot(deps.AgentDir), ".charts")})
	keeper := backups.NewKeeper(backups.Deps{Exec: executor, Vault: deps.Vault, Approver: approver(deps), Repository: setting(deps, backups.Setting), Default: backupsDefault(deps.AgentDir)})
	plans := changeplan.Deps{Exec: executor, Consulted: kit.Consulted, Keeper: keeper}
	if deps.AgentDir != "" {
		plans.AuditDir = filepath.Join(deps.AgentDir, "ops-logs")
	}
	if deps.Host != nil {
		plans.Approver = deps.Host
	}
	secrets := toolkit.SecretRequest(deps.Vault)
	store := backups.Tool(keeper)
	repos := gitops.Tools(gitops.Deps{Root: checkoutRoot(deps.AgentDir), Approver: approver(deps)})
	tools := append(kit.Tools(), repos...)
	some, all := technicians.Staffed(deps.Models)
	if some {
		gated := plans
		gated.Gate = changeplan.WorkerGate
		handOver := workerTool(deps, monitor, kit, func(own opstools.Kit) []toolkit.Tool {
			return append(append(own.Tools(), repos...), changeplan.Tool(gated), store, secrets)
		})
		if all {
			tools = slices.DeleteFunc(tools, func(tool toolkit.Tool) bool {
				return !slices.Contains([]string{opstools.TargetsName, opstools.ManualName, opstools.WaitName}, tool.Spec.Name)
			})
		}
		tools = slices.Insert(tools, 0, handOver)
	}
	return append(tools, changeplan.Tool(plans), store, secrets)
}

// setting reads a setting when the session has them.
func setting(deps adapter.Deps, key string) func() string {
	return func() string {
		if deps.Setting == nil {
			return ""
		}
		return deps.Setting(key)
	}
}

// backupsDefault is where backups go unless the user says otherwise.
func backupsDefault(agentDir string) string {
	if agentDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, ".endmin-cli", "backups")
		}
		return filepath.Join(os.TempDir(), "endmin-backups")
	}
	return filepath.Join(agentDir, "backups")
}

// checkoutRoot is where GitOps checkouts are kept: under the agent
// directory, so a later session fetches instead of cloning again.
func checkoutRoot(agentDir string) string {
	if agentDir == "" {
		return filepath.Join(os.TempDir(), "endmin-ops-checkouts")
	}
	return filepath.Join(agentDir, "ops-checkouts")
}

// approver is who is asked before a push; nobody when the session has no
// host.
func approver(deps adapter.Deps) remote.Approver {
	if deps.Host == nil {
		return nil
	}
	return deps.Host
}

// allToolNames are every tool an ops session may offer, with or without a
// worker, for the host to serve.
func allToolNames() []string {
	return append(toolkit.Names(build(nil, adapter.Deps{}, nil)), WorkerName)
}
