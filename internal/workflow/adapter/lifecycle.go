package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"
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
	Args    json.RawMessage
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
	Value   json.RawMessage
	Checks  []Check
}

type Check struct {
	Command  string `json:"command"`
	Passed   bool   `json:"passed"`
	Evidence string `json:"evidence,omitempty"`
}

type Remaining struct {
	Remaining []string `json:"remaining" desc:"What is left for the user or the next workflow, one item each; an empty list when nothing is left."`
}

var RemainingOutput = contract.For[Remaining]()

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
	// Held are the leases the harness keeps until the run ends.
	Held []lease.Lease
}

const (
	briefPriorFmt   = "\n\nThis builds on run %s of the %s workflow, which ended %s. Its report, as written:\n\n<prior-report>\n%s\n</prior-report>"
	briefContextFmt = "\n\nWhat the conversation settled:\n\n%s"
	briefProjectFmt = "\n\n%s"
	briefArgsFmt    = "\n\nArguments, as the input schema asks for them:\n\n%s"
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
	if len(b.Args) > 0 {
		text += fmt.Sprintf(briefArgsFmt, b.Args)
	}
	return text
}

const (
	returnHeadFmt        = "You are carrying on run %s of the %s workflow in a new session."
	returnInterrupted    = " The daemon stopped while it ran; nothing of the session it ran in is left but what follows."
	returnResultFmt      = "The %s workflow you called ended: %s. Its report, as written:\n\n<called-report>\n%s\n</called-report>"
	returnChangedFmt     = "\n\nFiles of the project it changed: %s."
	returnValueFmt       = "\n\nIts value: %s."
	returnChecksFmt      = "\n\nChecks it ran: %s."
	checkLineFmt         = "%s (%s)"
	checkPassed          = "passed"
	checkFailed          = "failed"
	returnHeldHead       = "Leases you hold:"
	returnHeldFmt        = "\n- %s"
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
		parts = append(parts, result)
	}
	if len(r.Held) > 0 {
		held := returnHeldHead
		for _, l := range r.Held {
			held += fmt.Sprintf(returnHeldFmt, l.Told())
		}
		parts = append(parts, held)
	}
	if r.Result != nil || r.Call != nil {
		parts = append(parts, returnCarryOn)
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
		if len(r.Result.Value) > 0 {
			text += fmt.Sprintf(returnValueFmt, r.Result.Value)
		}
		if len(r.Result.Checks) > 0 {
			text += fmt.Sprintf(returnChecksFmt, checksText(r.Result.Checks))
		}
		return text
	case r.Call != nil:
		return fmt.Sprintf(returnCallLostFmt, r.Call.Workflow)
	}
	return ""
}

func checksText(checks []Check) string {
	lines := make([]string, 0, len(checks))
	for _, check := range checks {
		state := checkFailed
		if check.Passed {
			state = checkPassed
		}
		lines = append(lines, fmt.Sprintf(checkLineFmt, check.Command, state))
	}
	return strings.Join(lines, "; ")
}

// FinishToolName is the tool a workflow without an end of its own finishes
// with.
const FinishToolName = "workflow_finish"

const (
	finishReplyFmt   = "The workflow has ended as %s. Stop now: the conversation goes back to Endmin."
	errFinishOutcome = "outcome must be done or blocked"
	errFinishReport  = "report must say what was found, changed and checked"
	errFinishValue   = "/value: missing; send the JSON the output schema asks for"
)

var finishDescription = prompt.New("workflow/tools/finish", "End this workflow and hand the conversation back. Call it once the task is done, or cannot be done, with the report the user and the next workflow read: what was found, what changed and was checked, and what is left. Then end your turn.")

var finishSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["outcome","report"],"properties":{"outcome":{"type":"string","enum":["done","blocked"],"description":"done when the task is done; blocked when it cannot be done, with the evidence in the report."},"report":{"type":"string","description":"Markdown: Findings, Changes and Next."}}}`)

// FinishTool ends a workflow that has no end of its own: its model calls it,
// and the workflow hands back what it reports.
func FinishTool(workflow string, output contract.Schema, finish func(Finished)) Tool {
	parameters := finishSchema
	if !output.IsZero() {
		parameters = finishSchemaWith(output)
	}
	var refused string
	return Tool{
		Spec: ToolSpec{Name: FinishToolName, Label: "Finish the workflow", Description: finishDescription.Text(), Parameters: parameters},
		Run: func(_ context.Context, params json.RawMessage, _ Update) (ToolResult, error) {
			var p struct {
				Outcome string          `json:"outcome"`
				Report  string          `json:"report"`
				Value   json.RawMessage `json:"value,omitempty"`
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
			if !output.IsZero() {
				if err := validateFinishValue(output, p.Value); err != nil {
					if refused != err.Error() {
						refused = err.Error()
						return ToolResult{Text: refused, IsError: true}, nil
					}
					outcome, p.Value = OutcomeBlocked, nil
					p.Report = strings.TrimSpace(p.Report) + "\n\n" + refused
				}
			}
			if finish != nil {
				finish(Finished{Workflow: workflow, Outcome: outcome, Report: p.Report, Value: p.Value})
			}
			return ToolResult{Text: fmt.Sprintf(finishReplyFmt, outcome), Terminate: true}, nil
		},
	}
}

type finishShape struct {
	Type                 string                     `json:"type"`
	AdditionalProperties bool                       `json:"additionalProperties"`
	Required             []string                   `json:"required"`
	Properties           map[string]json.RawMessage `json:"properties"`
}

func validateFinishValue(output contract.Schema, value json.RawMessage) error {
	if len(value) == 0 {
		return errors.New(errFinishValue)
	}
	if err := output.Validate(value); err != nil {
		return fmt.Errorf("/value: %w", err)
	}
	return nil
}

func finishSchemaWith(output contract.Schema) json.RawMessage {
	var shape finishShape
	if err := json.Unmarshal(finishSchema, &shape); err != nil {
		panic(err)
	}
	shape.Required = append(shape.Required, "value")
	shape.Properties["value"] = output.Raw()
	raw, err := json.Marshal(shape)
	if err != nil {
		panic(err)
	}
	return raw
}
