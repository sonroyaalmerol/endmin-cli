package coding

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const EventReviewed = "reviewed"

// ReviewedData is a reviewer's verdict on a pass or on the whole change, and
// what became of the findings of the review before it.
type ReviewedData struct {
	Kind     string `json:"kind"`
	Verdict  string `json:"verdict"`
	Findings string `json:"findings,omitempty"`
}

const TaskName = "coding_task"

const (
	lentPurpose      = " Small changes to the project's own files that the work needs, such as its Dockerfile or manifests, are made from here too; features are coding work."
	lentInstructions = "Make the whole change of the task above in the project, then run the checks it names."
)

var lentSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["task"],"properties":{"task":{"type":"string","description":"The whole change: what, where, why, and how to check it. The worker sees nothing else."}}}`)

var lentDescription = prompt.New("coding/lend/description", "Hand a change of the project's own files to a coding worker: its Dockerfile, manifests or chart in the repository, configuration, or a fix in its code. It edits the working tree, runs the checks you name, and reports Changes and Checks; /undo takes it back.")

var lentPrompt = prompt.New("coding/lend", "## Changes to the project's code\n\n"+
	"When the work needs a change in the project's own files, such as its Dockerfile, its manifests or Helm chart in the repository, its configuration or a fix in its code, hand it to {{tool \"coding_task\"}} instead of editing the files yourself. "+
	"A coding worker makes the change by the rules of the coding workflow and runs the checks you name; /undo takes it back. Give it the whole change and how to check it. "+
	"For a feature or a larger change, call the coding workflow with {{tool \"workflow_start\"}} instead.")

const wholeCodingRefusal = "This reads like a feature or a larger change, which is the coding workflow's whole process: call it with workflow_start, and you carry on with its report and the files it changed. " +
	"If it is one small change after all, call coding_task again with single set to true."

var (
	taskSteps = regexp.MustCompile(`(?m)^\s*(\d+[.)]|[-*])\s+\S`)
	taskFiles = regexp.MustCompile(`[\w./-]+\.(go|py|ts|tsx|js|jsx|rs|java|kt|rb|php|cs|c|h|cpp|swift|md|ya?ml|json|toml|sql|sh)\b`)
	taskNew   = regexp.MustCompile(`(?i)\b(new|add an?|create an?|build an?)\s+(\w+\s+)?(package|module|cli|command|program|service|feature|endpoint|api|subsystem|binary)\b`)
)

// wholeCoding finds tasks for the coding workflow's whole process: as a
// message would read, in three steps or more, over four files or more, or
// adding a package, program or feature of its own.
func wholeCoding(task string) bool {
	if workflow.ShouldStartWorkflowWith(task, nil) || taskNew.MatchString(task) {
		return true
	}
	files := map[string]bool{}
	for _, file := range taskFiles.FindAllString(task, -1) {
		files[file] = true
	}
	return len(taskSteps.FindAllString(task, -1)) >= 3 || len(files) >= 4
}

func Lending() *adapter.Lending {
	return &adapter.Lending{Tool: lent, Purpose: lentPurpose}
}

var lentSpec = adapter.Register(adapter.ToolSpec{Name: TaskName, Label: "Hand a change of the project to coding", Description: lentDescription.Text(), Parameters: lentSchema, Prompt: lentPrompt.Text()})

func lent(deps adapter.Deps) adapter.Tool {
	return toolkit.WholeWorkflow(adapter.LazyTool(lentSpec, func() adapter.Tool {
		runner := deps.Runner
		if runner == nil {
			runner = execrun.Runner{Env: deps.Env}
		}
		skips := failover.NewLedger(nil)
		workerDeps := Deps{
			Host: deps.Host, Runner: runner, Doer: deps.Doer, Registry: deps.Registry, Memory: deps.Memory,
			Monitor: worker.NewMonitor(deps.Host, deps.AgentDir).Guided(deps.Guide, Name).Guarded(deps.Repeats),
			Config: WorkerConfig{
				AgentDir: deps.AgentDir, Confined: confines(deps.Setting),
				Models: deps.Models, Secrets: deps.Secrets, ToModel: deps.ToModel, AgentLoop: deps.AgentLoop,
				Watch: deps.Watch, Env: deps.Env, Registry: deps.Registry, Memory: deps.Memory, Ask: asker(deps.Host),
				Metrics: deps.Metrics, TracerProvider: deps.TracerProvider,
			},
		}.withDefaults()
		return adapter.Tool{
			Spec: lentSpec,
			Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (result adapter.ToolResult, err error) {
				var args struct {
					Task string `json:"task"`
				}
				if err := json.Unmarshal(params, &args); err != nil || strings.TrimSpace(args.Task) == "" {
					return adapter.ToolResult{Text: "give the worker the whole change as task", IsError: true}, nil
				}
				cwd := deps.Host.Cwd()
				prompt := ImplementerPrompt(args.Task, NoPlanFile, lentInstructions)
				for _, advice := range []string{frontend.Scan(cwd).Guidance(args.Task), design.Guidance(args.Task)} {
					if advice != "" {
						prompt += "\n\n" + advice
					}
				}
				callDeps := workerDeps
				callDeps.Store, err = workflow.Open(deps.AgentDir, Contracts())
				if err != nil {
					return adapter.ToolResult{}, err
				}
				defer base.JoinErr(&err, callDeps.Store.Close)
				impl := NewImplementWorker(callDeps)
				impl.UseLedger(skips)
				return impl.Lend(ctx, cwd, prompt, args.Task, adapter.Update(update))
			},
		}
	}), wholeCoding, wholeCodingRefusal)
}

func (e *Engine) recordMemoryObservation(marker spec.Marker, outcome workflow.Outcome, markdown string) {
	store := e.cfg.Memory
	if store == nil || outcome != workflow.OutcomeDone {
		return
	}
	if marker.Stage != workflow.StageExecute && marker.Stage != workflow.StageResearch {
		return
	}
	obs := memory.Observation{
		RunID:   marker.ID,
		Stage:   stageName(marker.Stage),
		Summary: handoffSummary(markdown),
		Paths:   implement.ProjectPaths(e.host.Cwd(), markdown),
	}
	if err := store.AppendObservation(obs, true); err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyMemoryJournalFmt, err))
	}
}

func handoffSummary(markdown string) string {
	return base.Head(strings.TrimSpace(markdown), memoryJournalSummaryBytes)
}

const memoryJournalSummaryBytes = 1600
