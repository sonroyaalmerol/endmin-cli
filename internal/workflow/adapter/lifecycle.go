package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// A workflow is work that home, or another workflow, hands off: it starts
// from a Brief, runs in sessions of its own, and ends once with a Finished.
// Its caller pauses meanwhile (Driver.Suspend) and carries on once it ended
// (Driver.Resume), in a new driver and session built from what was kept, as
// after a restart.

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
	// Changed are the project's files, by their paths in it, that changed
	// while the workflow ran.
	Changed []string
	// Leases are what the workflow left up for its caller, to be taken down
	// once the caller is done with them.
	Leases []Lease
}

// Lease is something a workflow set up for its caller, such as a database
// for its tests, and how to take it down.
type Lease struct {
	// Workflow is the type that set it up, and takes it down; the host
	// fills it in.
	Workflow string `json:"workflow,omitempty"`
	What     string `json:"what"`
	Teardown string `json:"teardown"`
}

// Call is a workflow, or home, handing work to another workflow and waiting
// for it to end.
type Call struct {
	Brief
	Workflow string
	// Why the caller needs it, for the user and for the caller once it
	// carries on.
	Why string
}

// Return is what a paused run carries on from in a new session.
type Return struct {
	// Workflow and RunID are the run's own.
	Workflow string
	RunID    string
	Brief    Brief
	// Checkpoint is what Suspend gave when the run paused.
	Checkpoint string
	// Conversation is the run's own part of the transcript, which holds
	// the checkpoint too.
	Conversation string
	// Call is the call the run paused for; Result is how it ended, nil when
	// the daemon stopped before it did.
	Call   *Call
	Result *Finished
	// Interrupted says the run was in front when the daemon stopped.
	Interrupted bool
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

const (
	returnHeadFmt        = "You are carrying on run %s of the %s workflow in a new session."
	returnInterrupted    = " The daemon stopped while it ran; nothing of the session it ran in is left but what follows."
	returnResultFmt      = "The %s workflow you called ended: %s. Its report, as written:\n\n<called-report>\n%s\n</called-report>"
	returnChangedFmt     = "\n\nFiles of the project it changed: %s."
	returnLeasesHead     = "\n\nWhat it left up for you, taken down when you finish:"
	returnLeaseFmt       = "\n- %s"
	returnCallLostFmt    = "You had called the %s workflow, but the daemon stopped before it ended; call it again if you still need it."
	returnCarryOn        = "Carry on from where you called it. Background jobs of the earlier session are gone: start again what you still need."
	returnCarryOnResumed = "Carry on from where the work stopped."
)

// Text is what a session that carries a run on starts from: the run's brief,
// its part of the conversation, and how the call it waited for ended.
func (r Return) Text() string {
	head := fmt.Sprintf(returnHeadFmt, r.RunID, r.Workflow)
	if r.Interrupted {
		head += returnInterrupted
	}
	parts := []string{head, r.Brief.Text()}
	if conversation := strings.TrimSpace(r.Conversation); conversation != "" {
		parts = append(parts, conversation)
	} else if checkpoint := strings.TrimSpace(r.Checkpoint); checkpoint != "" {
		parts = append(parts, checkpoint)
	}
	if result := r.ResultText(); result != "" {
		parts = append(parts, result, returnCarryOn)
	} else {
		parts = append(parts, returnCarryOnResumed)
	}
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return strings.TrimSpace(p) == "" }), "\n\n")
}

// ResultText is how the call the run waited for ended; empty when it made
// none.
func (r Return) ResultText() string {
	switch {
	case r.Result != nil:
		text := fmt.Sprintf(returnResultFmt, r.Result.Workflow, r.Result.Outcome, strings.TrimSpace(r.Result.Report))
		if len(r.Result.Changed) > 0 {
			text += fmt.Sprintf(returnChangedFmt, strings.Join(r.Result.Changed, ", "))
		}
		if len(r.Result.Leases) > 0 {
			text += returnLeasesHead
			for _, lease := range r.Result.Leases {
				text += fmt.Sprintf(returnLeaseFmt, lease.What)
			}
		}
		return text
	case r.Call != nil:
		return fmt.Sprintf(returnCallLostFmt, r.Call.Workflow)
	}
	return ""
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
