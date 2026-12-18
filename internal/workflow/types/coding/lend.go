package coding

import (
	"context"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

// TaskName is the tool another workflow hands a change of the project to.
const TaskName = "coding_task"

const (
	lentPurpose      = " Small changes to the project's own files that the work needs, such as its Dockerfile or manifests, are made from here too; features are coding work."
	lentInstructions = "Make the whole change of the task above in the project, then run the checks it names."
	lentDescription  = "Hand a change of the project's own files to a coding worker: its Dockerfile, manifests or chart in the repository, configuration, or a fix in its code. It edits the working tree, runs the checks you name, and reports Changes and Checks; /undo takes it back."
)

var lentSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["task"],"properties":{"task":{"type":"string","description":"The whole change: what, where, why, and how to check it. The worker sees nothing else."}}}`)

var lentPrompt = prompt.New("coding/lend", "## Changes to the project's code\n\n"+
	"When the work needs a change in the project's own files, such as its Dockerfile, its manifests or Helm chart in the repository, its configuration or a fix in its code, hand it to {{tool \"coding_task\"}} instead of editing the files yourself. "+
	"A coding worker makes the change by the rules of the coding workflow and runs the checks you name; /undo takes it back. Give it the whole change and how to check it. "+
	"For a feature or a larger change, suggest that the user switch to the coding workflow with /switch-workflow coding; what this session did goes along.")

// Lending is what coding does for sessions of other workflows.
func Lending() *adapter.Lending {
	return &adapter.Lending{Tool: lent, Prompt: lentPrompt.Text(), Purpose: lentPurpose}
}

// lent is coding_task: one implementation pass without a run, in the
// session's project.
func lent(deps adapter.Deps) adapter.Tool {
	var (
		once sync.Once
		impl *ImplementWorker
	)
	return adapter.Tool{
		Spec: adapter.ToolSpec{Name: TaskName, Label: "Hand a change of the project to coding", Description: lentDescription, Parameters: lentSchema},
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Task string `json:"task"`
			}
			if err := json.Unmarshal(params, &args); err != nil || strings.TrimSpace(args.Task) == "" {
				return adapter.ToolResult{Text: "give the worker the whole change as task", IsError: true}, nil
			}
			once.Do(func() {
				runner := deps.Runner
				if runner == nil {
					runner = execrun.Runner{Env: deps.Env}
				}
				impl = NewImplementWorker(Deps{
					Host: deps.Host, Runner: runner, Doer: deps.Doer, Registry: deps.Registry, Memory: deps.Memory,
					Store:   workflow.New(deps.AgentDir, Contracts()),
					Monitor: worker.NewMonitor(deps.Host, deps.AgentDir).Guided(deps.Guide, Name),
					Config: WorkerConfig{
						Models: deps.Models, Secrets: deps.Secrets, ToModel: deps.ToModel, AgentLoop: deps.AgentLoop,
						Watch: deps.Watch, Env: deps.Env, Registry: deps.Registry, Memory: deps.Memory, Ask: asker(deps.Host),
						Metrics: deps.Metrics,
					},
				})
			})
			cwd := deps.Host.Cwd()
			prompt := ImplementerPrompt(args.Task, NoPlanFile, lentInstructions)
			for _, advice := range []string{frontend.Scan(cwd).Guidance(args.Task), design.Guidance(args.Task)} {
				if advice != "" {
					prompt += "\n\n" + advice
				}
			}
			return impl.pass(ctx, passInput{cwd: cwd, prompt: prompt, brief: args.Task}, adapter.Update(update))
		},
	}
}
