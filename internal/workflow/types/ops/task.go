package ops

import (
	"regexp"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

// TaskName is the tool a session of another workflow hands work on systems
// to, without leaving its own work.
const TaskName = "ops_task"

// TaskPrompt tells the model of another workflow when to use ops_task.
var TaskPrompt = prompt.New("ops/task", "## Work on servers, databases and clusters\n\n"+
	"When the work needs a system outside this project, such as changing data in a test database in Kubernetes or on a host reached by ssh, or looking at logs of a deployed version, hand it to {{tool \"ops_task\"}} instead of running ssh, kubectl or a database client with {{tool \"run_program\"}}. "+
	"It works by the rules of ops: it reads first, makes only changes the user approves, and backs up the files it changes. Give it the whole task with what you know: names, namespaces, hosts, what the code expects. "+
	"To deploy the project, or for longer work on systems, call the ops workflow with {{tool \"workflow_start\"}} instead; for something the work needs only for a while, such as a database for its tests, use {{tool \"lease_start\"}}.")

// wholeOps finds tasks that read like the ops workflow's whole process.
var wholeOps = regexp.MustCompile(`(?i)\b((re)?deploy(s|ed|ing)?|roll(ing|ed)? ?out|release to|helm (install|upgrade)|argo ?cd (app )?sync|kubectl apply|provision\w*|set ?up (an? |the )?(new )?(environment|staging|cluster|stack))\b`)

const wholeOpsRefusal = "This reads like deploying or setting up an environment, which is the ops workflow's whole process: call it with workflow_start, and you carry on once it ended. " +
	"For something the work needs only for a while, such as a database for tests, use lease_start. If this is one step after all, call ops_task again with single set to true."

var taskDescription = prompt.New("ops/tools/task", "Hand a task on systems outside this project to an ops technician: servers over ssh, Kubernetes clusters, databases and the like. "+
	"It investigates with read-only tools, reads manuals on the target, and makes only changes the user approves, backing up what they change. "+
	"Extremely risky changes come back to you with their evidence; those need the ops workflow. Give it the whole task in one message; it reports its findings and changes, and its remaining items as a list.")

// Lending is what ops does for sessions of other workflows.
func Lending() *adapter.Lending {
	return &adapter.Lending{Tool: Task, Purpose: TaskPurpose}
}

// TaskPurpose is what ops_task lets another workflow do without a switch.
const TaskPurpose = " Single tasks on servers, databases or clusters that the work needs, such as changing data in a test database, are done from here too; deploying is ops work."

// Task is ops_task for a session of another workflow. Its systems, ssh
// connections and manuals are the session's own; nothing is shared with an
// ops session.
func Task(deps adapter.Deps) toolkit.Tool {
	spec := workerTool(adapter.Deps{}, nil, newParts(nil, adapter.Deps{}, nil).kit, nil).Spec
	spec.Name, spec.Label, spec.Description, spec.Prompt = TaskName, "Hand a task on systems to ops", taskDescription.Text(), TaskPrompt.Text()
	return toolkit.WholeWorkflow(adapter.LazyTool(adapter.Register(spec), func() adapter.Tool {
		monitor := worker.NewMonitor(deps.Host, deps.AgentDir).Guided(deps.Guide, Name).Learning(deps.Hindsight)
		p := newParts(NewExecutor(deps), deps, nil)
		return workerTool(deps, monitor, p.kit, p.technician)
	}), wholeOps.MatchString, wholeOpsRefusal)
}
