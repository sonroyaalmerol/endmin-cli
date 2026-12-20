package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// A workflow is work that home hands off: it starts from a Brief, runs in
// sessions of its own, and ends once with a Finished, after which the
// conversation is home's again.

// Entry is a point a workflow can start at, such as a coding run's design
// stage.
type Entry struct {
	Name string
	// Description says, for home's model, when to start there.
	Description string
}

// Brief is what a workflow starts from.
type Brief struct {
	// Task is the work, self-contained.
	Task string
	// Entry is the name of one of the type's Entries; empty is the first.
	Entry string
	// Context is what the entry builds on, in home's words.
	Context string
	// From names the finished run the work builds on; the host puts that
	// run, its report whole, in Prior.
	From  string
	Prior *Finished
	// Project is the state of the project the work happens in, such as its
	// Git branch and changes.
	Project string
}

// Outcome is how a workflow ended.
type Outcome string

const (
	OutcomeDone    Outcome = "done"
	OutcomeBlocked Outcome = "blocked"
	OutcomeStopped Outcome = "stopped"
)

// Finished is what a workflow hands back when it ends.
type Finished struct {
	Workflow string
	RunID    string
	Outcome  Outcome
	// Report is the workflow's last report, whole.
	Report string
}

const (
	briefPriorFmt   = "\n\nThis builds on run %s of the %s workflow, which ended %s. Its report, as written:\n\n<prior-report>\n%s\n</prior-report>"
	briefContextFmt = "\n\nWhat the conversation settled:\n\n%s"
	briefProjectFmt = "\n\n%s"
)

// Text is the brief as a workflow without stages reads it in its first
// message.
func (b Brief) Text() string {
	text := strings.TrimSpace(b.Task)
	if context := strings.TrimSpace(b.Context); context != "" {
		text += fmt.Sprintf(briefContextFmt, context)
	}
	if b.Prior != nil {
		text += fmt.Sprintf(briefPriorFmt, b.Prior.RunID, b.Prior.Workflow, b.Prior.Outcome, strings.TrimSpace(b.Prior.Report))
	}
	if project := strings.TrimSpace(b.Project); project != "" {
		text += fmt.Sprintf(briefProjectFmt, project)
	}
	return text
}

// FinishToolName is the tool a workflow without an end of its own finishes
// with.
const FinishToolName = "workflow_finish"

const (
	finishDescription = "End this workflow and hand the conversation back. Call it once the task is done, or cannot be done, with the report the user and the next workflow read: what was found, what changed and was checked, and what is left. Then end your turn."
	finishReplyFmt    = "The workflow has ended as %s. Stop now: the conversation goes back to Endmin."
	errFinishOutcome  = "outcome must be done or blocked"
	errFinishReport   = "report must say what was found, changed and checked"
)

var finishSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["outcome","report"],"properties":{"outcome":{"type":"string","enum":["done","blocked"],"description":"done when the task is done; blocked when it cannot be done, with the evidence in the report."},"report":{"type":"string","description":"Markdown: Findings, Changes and Next."}}}`)

// FinishTool ends a workflow that has no end of its own: its model calls it,
// and the workflow hands back what it reports.
func FinishTool(workflow string, finish func(Finished)) Tool {
	return Tool{
		Spec: ToolSpec{Name: FinishToolName, Label: "Finish the workflow", Description: finishDescription, Parameters: finishSchema},
		Run: func(_ context.Context, params json.RawMessage, _ Update) (ToolResult, error) {
			var p struct {
				Outcome string `json:"outcome"`
				Report  string `json:"report"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return ToolResult{Text: err.Error(), IsError: true}, nil
			}
			outcome := Outcome(strings.ToLower(strings.TrimSpace(p.Outcome)))
			if outcome != OutcomeDone && outcome != OutcomeBlocked {
				return ToolResult{Text: errFinishOutcome, IsError: true}, nil
			}
			if strings.TrimSpace(p.Report) == "" {
				return ToolResult{Text: errFinishReport, IsError: true}, nil
			}
			if finish != nil {
				finish(Finished{Workflow: workflow, Outcome: outcome, Report: p.Report})
			}
			return ToolResult{Text: fmt.Sprintf(finishReplyFmt, outcome), Terminate: true}, nil
		},
	}
}
