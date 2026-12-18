package ops

import (
	"context"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/prompt"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

// TaskName is the tool a session of another workflow hands work on systems
// to, without leaving its own work.
const TaskName = "ops_task"

// TaskPrompt tells the model of another workflow when to use ops_task.
var TaskPrompt = prompt.New("ops/task", "## Work on servers, databases and clusters\n\n"+
	"When the work needs a system outside this project, such as changing data in a test database in Kubernetes or on a host reached by ssh, or looking at logs of a deployed version, hand it to {{tool \"ops_task\"}} instead of using bash with ssh, kubectl or a database client. "+
	"It works by the rules of ops: it reads first, changes only through plans the user approves, and backs up the files it changes. Give it the whole task with what you know: names, namespaces, hosts, what the code expects. "+
	"For deploying the project or longer work on systems, suggest that the user switch to the ops workflow with /switch-workflow ops; what this session did goes along.")

const taskDescription = "Hand a task on systems outside this project to an ops technician: servers over ssh, Kubernetes clusters, databases and the like. " +
	"It investigates with read-only tools, reads manuals on the target, and changes only through change plans the user approves, backing up what they change. " +
	"Extremely risky plans come back to you with their evidence; those need the ops workflow. Give it the whole task in one message; it reports Findings, Changes and Next."

// Lending is what ops does for sessions of other workflows.
func Lending() *adapter.Lending {
	return &adapter.Lending{Tool: Task, Prompt: TaskPrompt.Text(), Purpose: TaskPurpose}
}

// TaskPurpose is what ops_task lets another workflow do without a switch.
const TaskPurpose = " Single tasks on servers, databases or clusters that the work needs, such as changing data in a test database, are done from here too; deploying is ops work."

// Task is ops_task for a session of another workflow. Its systems, ssh
// connections and manuals are the session's own; nothing is shared with an
// ops session.
func Task(deps adapter.Deps) toolkit.Tool {
	var (
		once sync.Once
		tool toolkit.Tool
	)
	build := func() toolkit.Tool {
		once.Do(func() {
			monitor := worker.NewMonitor(deps.Host, deps.AgentDir).Guided(deps.Guide, Name)
			p := newParts(newExecutor(deps), deps, nil)
			tool = workerTool(deps, monitor, p.kit, p.technician)
		})
		return tool
	}
	spec := workerTool(adapter.Deps{}, nil, newParts(nil, adapter.Deps{}, nil).kit, nil).Spec
	spec.Name, spec.Label, spec.Description = TaskName, "Hand a task on systems to ops", taskDescription
	return toolkit.Tool{
		Spec: spec,
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			return build().Run(ctx, params, update)
		},
	}
}
