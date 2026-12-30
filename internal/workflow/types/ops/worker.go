package ops

import (
	"context"
	_ "embed"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"os"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

// WorkerName is the tool the primary model hands tasks to a technician with.
const WorkerName = "ops_worker"

const (
	workerDeadline    = 45 * time.Minute
	defaultGateWait   = 15 * time.Second
	gateWaitingNotice = "waiting for another ops technician to finish"
)

var gateWaitEvery = defaultGateWait

//go:embed worker.md
var workerText string

//go:embed platforms/linux.md
var linuxText string

//go:embed platforms/windows.md
var windowsText string

//go:embed platforms/network.md
var networkText string

//go:embed platforms/kubernetes.md
var kubernetesText string

// workerPrompt is what every technician is told; the platform notes follow.
var (
	workerPrompt    = prompt.New("ops/worker.md", workerText)
	linuxNotes      = prompt.New("ops/platforms/linux.md", linuxText)
	windowsNotes    = prompt.New("ops/platforms/windows.md", windowsText)
	networkNotes    = prompt.New("ops/platforms/network.md", networkText)
	kubernetesNotes = prompt.New("ops/platforms/kubernetes.md", kubernetesText)
)

// technicians are the workers, one for each platform a survey can find.
var technicians = worker.Team{
	General: spec.Technician,
	Prompt:  workerPrompt,
	Specialists: []worker.Specialist{
		{Kind: string(remote.PlatformLinux), Role: spec.LinuxTechnician, Notes: linuxNotes},
		{Kind: string(remote.PlatformWindows), Role: spec.WindowsTechnician, Notes: windowsNotes},
		{Kind: string(remote.PlatformNetwork), Role: spec.NetworkTechnician, Notes: networkNotes},
		{Kind: string(opstools.PlatformKubernetes), Role: spec.KubernetesTechnician, Notes: kubernetesNotes},
	},
}

var workerDescription = prompt.New("ops/tools/worker", "Hand an ops task to a worker model, which is much cheaper than you: it investigates with the read-only tools, "+
	"reads manuals, and makes changes the user approves. It cannot make extremely risky changes; "+
	"those come back to you with its evidence. Give it the whole task in one message; it reports its findings and changes, and its remaining items as a list. "+
	"The harness checks what each target is and picks the technician for it: Linux and Unix, Windows, network, or Kubernetes. "+
	"Give systems of different platforms separate tasks unless the problem spans them.")

var workerSpec = adapter.Register(adapter.ToolSpec{
	Name:          WorkerName,
	ExecutionMode: adapter.ExecutionParallel,
	ReadOnly:      spec.BoolPtr(false),
	Label:         "Hand a task to an ops technician",
	Description:   workerDescription.Text(),
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["task"],"properties":{` +
		`"task":{"type":"string","description":"The whole task: the goal, what is already known and what to report. The worker sees nothing else."},` +
		opstools.SystemsProperties + `}}`),
})

// workerTool hands a task to the technician for its targets. tools makes the
// tools of one worker from its own copy of kit.
func workerTool(deps adapter.Deps, monitor *worker.Monitor, kit opstools.Kit, tools func(opstools.Kit) []toolkit.Tool) toolkit.Tool {
	workspace := os.TempDir()
	if deps.Host != nil && deps.Host.Cwd() != "" {
		workspace = deps.Host.Cwd()
	}
	base := worker.Config{
		AgentLoop:      deps.AgentLoop,
		Monitor:        monitor,
		Ledger:         failover.NewLedger(nil),
		Stage:          spec.StageOperate,
		Workspace:      workspace,
		Builtins:       written.Tools,
		Deadline:       workerDeadline,
		Metrics:        deps.Metrics,
		TracerProvider: deps.TracerProvider,
		OnAccount:      deps.OnAccount,
	}
	if deps.Registry != nil {
		base.Runnable = deps.Registry.Runnable
	}
	gate := make(chan struct{}, 1)
	return toolkit.Tool{
		Spec: workerSpec,
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Task string `json:"task"`
				opstools.Systems
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if strings.TrimSpace(args.Task) == "" {
				return toolkit.Fail("give the worker a task"), nil
			}
			select {
			case gate <- struct{}{}:
			default:
				if err := waitForGate(ctx, gate, update); err != nil {
					return adapter.ToolResult{}, err
				}
			}
			defer func() {
				select {
				case <-gate:
				default:
				}
			}()
			own := kit.Again()
			if update != nil {
				update("checking what the targets are")
			}
			survey, err := own.Survey(ctx, args.Systems)
			switch {
			case ctx.Err() != nil:
				return adapter.ToolResult{}, ctx.Err()
			case err != nil:
				return toolkit.Fail("no worker was started: %v", err), nil
			}
			kinds := make([]string, len(survey.Platforms))
			for i, platform := range survey.Platforms {
				kinds[i] = string(platform)
			}
			models := deps.ModelConfig()
			cfg := base
			cfg.Client = llm.NewClient(models, llm.KeyResolver{Providers: models.Providers, AgentDir: deps.AgentDir, Secrets: deps.Secrets}, deps.Doer, deps.ToModel)
			cfg.Client.Metrics = deps.Metrics
			if source, ok := deps.Secrets.(llm.AccountSource); ok {
				cfg.Client.Accounts = source
			}
			cfg.Role, cfg.SystemPrompt = technicians.For(kinds...)
			cfg.Models = worker.Chain(models, cfg.Role)
			if len(cfg.Models) == 0 {
				return toolkit.Fail("no model is configured for the %s role; do this task yourself with ops_exec and the read tools", cfg.Role), nil
			}
			cfg.Tools = tools(own)
			output, model, err := worker.Run(ctx, cfg, survey.Introduction+"\n"+args.Task, update)
			switch {
			case err != nil && ctx.Err() != nil:
				return adapter.ToolResult{}, ctx.Err()
			case err != nil:
				return toolkit.Fail("The worker could not finish: %v", err), nil
			}
			result, err := worker.Report(model, output)
			if err != nil {
				return toolkit.Fail("The worker could not finish: %v", err), nil
			}
			return result, nil
		},
	}
}

func waitForGate(ctx context.Context, gate chan<- struct{}, update adapter.Update) error {
	tick := time.NewTicker(gateWaitEvery)
	defer tick.Stop()
	for {
		if update != nil {
			update(gateWaitingNotice)
		}
		select {
		case gate <- struct{}{}:
			return nil
		case <-tick.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
