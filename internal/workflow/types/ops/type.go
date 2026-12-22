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
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/changeplan"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/gitops"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

// Name identifies the ops workflow in settings and run state.
const Name = "ops"

//go:embed prompt.md
var routing string

// routingPrompt is the system prompt of every ops session.
var routingPrompt = prompt.New("ops/prompt.md", routing)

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
		Lead:        spec.OpsOrchestrator,
		Title:       "Ops",
		Description: "Operating live systems, including the user’s own computer. Choose Ops for installing applications or games, configuring launchers, troubleshooting peripherals and drivers, changing kernel settings, and managing local users or permissions. Also covers inspecting and changing servers, containers, Kubernetes clusters, networks and cloud services over ssh, kubectl, the Cloudflare API and similar tools, including changing their desired state in Git: GitOps repositories, Kubernetes manifests, Helm values and kustomizations that Argo CD or Flux apply.",
		Prompt:      routingPrompt.Text(),
		Describe: func(models spec.ModelConfig) adapter.Description {
			return toolkit.Describe(build(nil, adapter.Deps{Models: models.Now}, nil, nil))
		},
		Tools: allToolNames(),
		New:   New,
		Lends: Lending(),
	}
}

// New builds the driver of one ops session.
func New(deps adapter.Deps) (adapter.Driver, error) {
	executor := NewExecutor(deps)
	monitor := worker.NewMonitor(deps.Host, deps.AgentDir).Guided(deps.Guide, Name)
	done := &journal{auditDir: auditDir(deps.AgentDir)}
	options := toolkit.Options{Blocked: blocked, Commands: []toolkit.Command{{
		Spec: worker.LogsCommandSpec,
		Run:  func(ctx context.Context, _ string) error { return monitor.BrowseLogs(ctx) },
	}, {
		Spec: adapter.CommandSpec{Name: "plans", Description: "Review change plans and rollback results in this Ops session"},
		Run: func(ctx context.Context, _ string) error {
			if deps.Host != nil {
				deps.Host.Editor(ctx, "Change plans", done.history())
			}
			return nil
		},
	}}}
	if deps.Vault != nil {
		options.Redact = deps.Vault.Redact
	}
	options.Handover = done.text
	options.Open = opener(deps)
	return toolkit.NewDriver(build(executor, deps, monitor, done), options)
}

// NewExecutor runs commands on the targets of a session.
func NewExecutor(deps adapter.Deps) *remote.Executor {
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
	if deps.Host != nil {
		executor.LocalDir = deps.Host.Cwd()
		executor.Approver = deps.Host
	}
	return executor
}

// journal keeps what a session did to systems, for the next workflow.
type journal struct {
	mu       sync.Mutex
	auditDir string
	plans    []string
	targets  func() []string
}

func (j *journal) applied(report string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.plans = append(j.plans, report)
}

func (j *journal) text() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var b base.TextBuffer
	if j.targets != nil {
		if targets := j.targets(); len(targets) > 0 {
			slices.Sort(targets)
			b.Addf("Systems worked on: %s.\n", strings.Join(targets, ", "))
		}
	}
	for _, plan := range j.plans {
		b.Addf("Change plan:\n%s\n", plan)
	}
	return strings.TrimSpace(b.String())
}

func (j *journal) history() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.plans) == 0 {
		if audit := changeplan.AuditHistory(j.auditDir, historyPlans); audit != "" {
			return audit
		}
		return "No change plans have reported results in this Ops session."
	}
	reports := slices.Clone(j.plans)
	slices.Reverse(reports)
	return strings.Join(reports, "\n\n")
}

const (
	historyName  = "ops_plan_history"
	historyPlans = 10
)

func auditDir(agentDir string) string {
	if agentDir == "" {
		return ""
	}
	return filepath.Join(agentDir, "ops-logs")
}

func (j *journal) historyTool() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{Name: historyName, Label: "Review change plans", Description: "Read plan results, newest first, including interrupted steps and rollback outcomes. After a restart it reads the shared audit log, which may include other Ops sessions. Does not execute commands.", Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`)},
		Run: func(context.Context, json.RawMessage, adapter.Update) (adapter.ToolResult, error) {
			return toolkit.Text(j.history()), nil
		},
	}
}

// build puts the primary model's tools together. With a worker model it keeps
// only what judgement needs: delegation, targets, manuals, waiting, plans and
// secrets.
// The workers get every read tool and a change_plan that refuses extremely
// risky plans. Where some platform has no worker, the primary model has the
// read tools as well.
func build(executor *remote.Executor, deps adapter.Deps, monitor *worker.Monitor, done *journal) []toolkit.Tool {
	p := newParts(executor, deps, done)
	tools := append(p.kit.Tools(), p.repos...)
	some, all := technicians.Staffed(deps.ModelConfig())
	if some {
		handOver := workerTool(deps, monitor, p.kit, p.technician)
		if all {
			tools = slices.DeleteFunc(tools, func(tool toolkit.Tool) bool {
				return !slices.Contains([]string{opstools.TargetsName, opstools.ManualName, opstools.WaitName}, tool.Spec.Name)
			})
		}
		tools = slices.Insert(tools, 0, handOver)
	}
	tools = append(tools, changeplan.Tool(p.plans), done.historyTool(), p.store, p.secrets, p.makes, adapter.FinishTool(Name, finisher(deps, done)))
	return append(tools, memory.Tools(deps.Memory)...)
}

// finisher hands the session's work back, with what it did to systems after
// the report.
func finisher(deps adapter.Deps, done *journal) func(adapter.Finished) {
	return func(f adapter.Finished) {
		if done != nil {
			if text := done.text(); text != "" {
				f.Report = strings.TrimSpace(f.Report) + "\n\n" + text
			}
		}
		if deps.Finish != nil {
			deps.Finish(f)
		}
	}
}

// opener opens an ops session with first as its first message.
func opener(deps adapter.Deps) func(context.Context, string) error {
	return func(ctx context.Context, first string) error {
		_, err := deps.Host.NewSession(ctx, spec.NewSessionSpec{Send: &spec.SendSpec{Text: first}})
		return err
	}
}

// parts are the tools of ops, put together once for a session.
type parts struct {
	kit     opstools.Kit
	plans   changeplan.Deps
	repos   []toolkit.Tool
	store   toolkit.Tool
	secrets toolkit.Tool
	makes   toolkit.Tool
}

func newParts(executor *remote.Executor, deps adapter.Deps, done *journal) parts {
	sshConfig := ""
	if home, err := os.UserHomeDir(); err == nil {
		sshConfig = filepath.Join(home, ".ssh", "config")
	}
	account := cloudflare.New(deps)
	kit := opstools.New(opstools.Deps{Exec: executor, SSHConfig: sshConfig, Systems: map[string]string{cloudflare.Target: cloudflare.Introduction.Text().String()}, Cache: filepath.Join(CheckoutRoot(deps.AgentDir), ".charts")})
	keeper := backups.NewKeeper(backups.Deps{Exec: executor, Vault: deps.Vault, Approver: approver(deps), Repository: setting(deps, backups.Setting), Default: backups.DefaultRepository(deps.AgentDir), Setting: deps.Setting})
	plans := changeplan.Deps{Exec: executor, Consulted: kit.Consulted, Keeper: keeper, Systems: map[string]changeplan.System{cloudflare.Target: account}}
	if done != nil {
		done.targets = kit.Targets
		plans.Applied = func(report string) {
			if deps.Vault != nil {
				report = deps.Vault.Redact(report)
			}
			done.applied(report)
		}
	}
	plans.AuditDir = auditDir(deps.AgentDir)
	if deps.Host != nil {
		plans.Approver = deps.Host
	}
	return parts{
		kit: kit, plans: plans, store: backups.Tool(keeper), secrets: toolkit.SecretRequest(deps.Vault), makes: toolkit.SecretGenerate(deps.Vault),
		repos: append(gitops.Tools(gitops.Deps{Root: CheckoutRoot(deps.AgentDir), Approver: approver(deps)}), account.Tool()),
	}
}

// technician are the tools of a worker: every read tool, and a change_plan
// that refuses extremely risky plans.
func (p parts) technician(own opstools.Kit) []toolkit.Tool {
	gated := p.plans
	gated.Gate = changeplan.WorkerGate
	return append(append(own.Tools(), p.repos...), changeplan.Tool(gated), p.store, p.secrets, p.makes)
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

// CheckoutRoot is where GitOps checkouts are kept: under the agent
// directory, so a later session fetches instead of cloning again.
func CheckoutRoot(agentDir string) string {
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
	return append(toolkit.Names(build(nil, adapter.Deps{}, nil, nil)), WorkerName)
}
