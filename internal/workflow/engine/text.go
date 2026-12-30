package engine

import (
	"errors"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// The engine's tools and commands, and how sessions name themselves to it.
const (
	ToolControl = "workflow_control"
	ToolHandoff = "workflow_handoff"

	CmdStart = "workflow"
	CmdBegin = "workflow-begin"
	CmdNext  = "workflow-next"

	SourceExtension   = "extension"
	StopReasonError   = "error"
	StopReasonAborted = "aborted"

	BeginInherit = "--inherit"
	BeginStage   = "/workflow-begin"
	BeginCommand = "/workflow-begin --inherit"
	NextOperator = "/workflow-next"
	NextAuto     = "/workflow-next --auto"
)

// The events of a run.
const (
	EventOutputRejected = "output_rejected"
	EventOutputAccepted = "output_accepted"
	EventRecovery       = "recovery"
	EventTransition     = "transition"
)

type OutputRejectedData struct {
	Stage      string   `json:"stage"`
	Violations []string `json:"violations"`
}

type OutputAcceptedData struct {
	Stage    string `json:"stage"`
	Path     string `json:"path"`
	Outcome  string `json:"outcome"`
	Markdown string `json:"markdown,omitempty"`
}

// RecoveryData says a blocked stage sent the run into a recovery pass.
type RecoveryData struct {
	Stage string `json:"stage"`
	Pass  int    `json:"pass"`
}

// TransitionData announces a gap between turns while the workflow hands one
// stage over to the next. Active flips true while the gap is open and false as
// soon as the workflow settles without starting a new turn, so a front end can
// keep its loading indicator alive across the handover.
type TransitionData struct {
	Active bool   `json:"active"`
	Label  string `json:"label,omitempty"`
}

var ErrHandoffBudget = errors.New(workflow.ErrHandoffBudget)

const (
	ErrInvalidStageFmt    = "unknown stage %q"
	ErrStageAlreadyActive = "A workflow stage is already active here; use workflow_control to change course."
	ErrTaskInvalid        = "The workflow requires a nonempty task."
	ErrNoActiveStage      = "No active workflow stage here. For new work use workflow_start."
	ErrNoStageActive      = "No workflow stage is active."
	NeedsContextFmt       = "Starting at %s needs context: the findings and decisions it relies on."

	NotifyNotStartedFmt    = "%s session was not started. Task saved in %s."
	NotifyInheritFailedFmt = "Could not inherit %s/%s. No prompt was sent. Choose a model with /model; your next message starts the stage."
	NotifyCouldNotStartFmt = "Could not start stage: %s"
	NotifyCannotAdvanceFmt = "Cannot advance the workflow: %s"
	NotifySwitchingFmt     = "Switching to %s as requested."
	NotifyPausedFmt        = "The workflow paused after %s. Your next message continues it."
	NotifyCompleteFmt      = "Workflow complete: %s"
	NotifyEscalatedFmt     = "The workflow is still blocked and the tree has not changed since the last recovery pass: %s. Your next message is kept as guidance for every later stage and starts another recovery pass."
	NotifyRecoveryFmt      = "%s was blocked. Starting recovery pass %d in %s."
	NotifyModelStoppedFmt  = "The model stopped %s with an error. Your next message continues the stage."
	NotifyCannotResumeFmt  = "Cannot resume the workflow: %s"
	NotifyResumeReadFmt    = "Could not read the workflow state on resume: %s"
	NotifyResumeRestartFmt = "Restarting %s of %s in a new agent session."

	ReplyPausingFmt      = "The workflow will pause after %s."
	ReplyResumingNow     = "Resuming; endmin continues when this turn settles. Stop now."
	ReplyResumed         = "Resumed; finish this stage normally."
	ReplyStopped         = "Workflow stopped. All tools are available again; continue the conversation normally."
	ReplySwitchingFmt    = "Switching to %s when this turn settles. Stop now."
	ReplyHandoffSavedFmt = "Handoff saved: %s. Stop now; endmin applies outcome \"%s\" automatically when this turn settles."
	RedoNoteFmt          = "- %s\n"
)

var handoffDesc = prompt.New("workflow/engine/handoff", "Save the Markdown handoff for the active workflow stage and choose its outcome. endmin continues automatically: it opens the stage the outcome leads to, ends the run, or sends the evidence of a blocked stage back to a recovery pass.")

const (
	controlStageDesc = "Target stage for jump."
	controlBriefDesc = "For jump: when skipping ahead, everything the target stage relies on; when going back, what to change or redo."

	controlSchema     = `{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["jump","pause","resume","stop"]},"stage":{"type":"string","enum":%s,"description":%s},"brief":{"type":"string","description":%s}}}`
	handoffToolSchema = `{"type":"object","required":["markdown","outcome"],"properties":{"markdown":{"type":"string","minLength":1},"outcome":{"type":"string","enum":%s,"description":%s}}}`
)

// outcomeMeaning is what the outcomes mean in a workflow that does not say.
var outcomeMeaning = map[workflow.Outcome]string{
	workflow.OutcomeAdvance: "continue to the next stage",
	workflow.OutcomeFast:    "skip ahead, because the work is small and clear",
	workflow.OutcomeDone:    "the run is complete",
	workflow.OutcomeBlocked: "the approach cannot work; record the evidence so a recovery pass can find another",
}

func init() { prompt.Tools(ToolControl, ToolHandoff) }
