package workflow

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/pipeline"
)

const (
	StatusKey = "mwp"

	ErrOutcomeInvalid        = "outcome must be exactly one of: advance, done, blocked"
	ErrExecuteNeedsImplement = "Execute changes go through implement_worker. Delegate the plan to it, then review and verify the result yourself. If no implementation model is available, use outcome blocked."
	ErrResearchNeedsDiscover = "Run agy_worker discovery for this run before saving the Research handoff."
	ErrMidStageCannotEnd     = "Design and Plan cannot end the run. Use outcome advance, or blocked with the evidence for a recovery pass."
	ErrHandoffBudget         = "Handoff rejected 5 times this turn. Stop retrying; record the blocking evidence in the handoff and use outcome blocked."

	HandoffRejectedHead    = "The handoff was not saved; fix every problem below:"
	HandoffRejectedTailFmt = "Required ## headings: %s. Allowed outcomes: %s. Save %s and call mwp_handoff again (attempt %d of %d)."
	HandoffRepairFmt       = "The %s stage has no accepted handoff yet. Write %s with these ## headings, each with real content: %s. Allowed outcomes: %s. Then call mwp_handoff with that markdown; it is validated against the stage's Output contract."

	ErrAdhocBudget = "The last MWP run finished and this request already changes more than 3 files. Substantial work goes through MWP: call mwp_start with a self-contained task, the fitting entry stage (execute when the change is concrete) and context from the finished run, or stop and ask the operator. Small localized fixes stay allowed."

	ErrJumpCurrentStage = "That is the current stage; keep working here instead."
	ErrJumpNeedsTarget  = "Jump needs a target stage."
	JumpNeedsBriefFmt   = "Skipping ahead needs a brief: write what %s should rely on (findings, decisions, the plan) so it replaces the skipped handoffs."

	ErrExecuteWorkerReview   = "In Execute you review the implementation yourself; agy_worker is only for quick read-only exploration of committed source here."
	ErrWorkerResearchOnly    = "Use the worker only for this run's Research discovery."
	ErrImplementWorkerStage  = "The implementation worker runs only in Execute."
	ErrExecuteDirectWrite    = "In Execute you orchestrate: send code changes to implement_worker with precise instructions, then verify. You may write only the run's notes such as execution.md."
	ErrPreExecuteToolBlocked = "Before Execute only read, the stage tools, Research's web and outside-repo listing tools, and mwp_handoff are available."

	StatusStageFmt       = "MWP %s: %s"
	StatusPausingFmt     = "MWP %s: %s (pausing)"
	StatusPausedAfterFmt = "MWP %s: paused after %s"
	StatusCompleteFmt    = "MWP %s: complete"
	StatusEscalatedFmt   = "MWP %s: needs operator guidance"
	StatusClosedFmt      = "MWP %s: closed; chat freely"

	NudgeFmt               = "The %s stage is not finished. Continue autonomously; do not wait for the operator. When done, call mwp_handoff with outcome advance, done, or blocked as the stage contract defines."
	EndedWithoutHandoffFmt = "MWP %s ended without a handoff. Add guidance with /mwp-override, then ask it to continue."

	NotifyTurnInterrupted       = "Autonomous MWP stopped because the turn was interrupted. Use /mwp-continue to proceed."
	NotifyHaltWithoutHandoffFmt = "MWP halted after a recovery pass without an accepted handoff: %s. Add guidance with /mwp-override <instruction>, then /mwp-continue."
	NotifyAutoStartResearch     = "Opening a fresh MWP Research session."
	NotifyVerdictHaltFmt        = "MWP halted on the classifier verdict: %s"
	NotifyOverrideRecorded      = "Override recorded; it applies to this and every later stage."
	NotifyNoStageInSession      = "No MWP stage in this session."
	NotifyNoPrimaryModel        = "No primary model is selected. Choose a model with /model, then run /mwp-begin."
	NotifyStageStillRunning     = "This stage is still running. Use /mwp-override to steer it, or start the new task after it finishes."
	NotifyUsageMWP              = "Usage: /mwp <task> (up to 16 KiB)"
	NotifyUsageOverride         = "Usage (inside an MWP stage): /mwp-override <instruction>"

	ReviseHeadFmt = "The %s stage output needs revision: %s"
	ReviseNoteFmt = "- (revise %s) %s\n"

	CmdMWPDesc         = "Start a durable workflow in a fresh Research session"
	CmdMWPBeginDesc    = "Start a pending stage with the inherited primary model"
	CmdMWPNextDesc     = "Apply the saved stage outcome now (used automatically between stages)"
	CmdMWPPauseDesc    = "Stop the autonomous workflow after the current stage"
	CmdMWPContinueDesc = "Resume the autonomous workflow after a pause or escalation"
	CmdMWPOverrideDesc = "Give the autonomous workflow an instruction that applies now and to every later stage"

	ToolMWPStartLabel   = "Start MWP workflow"
	ToolMWPStartDesc    = "Start the autonomous workflow for a substantial coding request (including follow-ups like 'fix it' after an audit) once this turn settles. Choose the entry stage from what the user asked and what is already known: research when facts are missing (default), design when findings exist and the user wants a fix or approach chosen, plan when the approach is decided, execute when the change is concrete enough to implement now. Pass a self-contained task, never secrets or the transcript. For stages after research, pass context with the findings/decisions that stage relies on. Do not use for questions or small fixes."
	ToolMWPControlLabel = "Change MWP course"
	ToolMWPControlDesc  = "Act on the operator's natural-language request to change the workflow: jump to a stage (skip ahead or go back/redo), pause after this stage, resume, or stop the workflow entirely. Only call this when the operator asked for it."
	ToolMWPHandoffLabel = "Save MWP handoff"
	ToolMWPHandoffDesc  = "Save the Markdown handoff for the active MWP stage and choose its outcome. endmin-cli continues automatically: advance opens the next stage, done ends the run (Research audit-only or finished Execute), blocked sends the evidence back to a recovery Research pass."
)

func JumpNeedsBriefText(stage int) string {
	return fmt.Sprintf(JumpNeedsBriefFmt, Stages[stage].Label)
}

func StatusStage(id string, stage int) string {
	return fmt.Sprintf(StatusStageFmt, id, Stages[stage].Label)
}

func StatusPausing(id string, stage int) string {
	return fmt.Sprintf(StatusPausingFmt, id, Stages[stage].Label)
}

func StatusPausedAfter(id string, stage int) string {
	return fmt.Sprintf(StatusPausedAfterFmt, id, Stages[stage].Label)
}

func StatusComplete(id string) string {
	return fmt.Sprintf(StatusCompleteFmt, id)
}

func StatusEscalated(id string) string {
	return fmt.Sprintf(StatusEscalatedFmt, id)
}

func StatusClosed(id string) string {
	return fmt.Sprintf(StatusClosedFmt, id)
}

func RepairText(stage int, path string) string {
	schema, ok := pipeline.Lookup(pipeline.StageID(Stages[stage].Name))
	if !ok {
		return fmt.Sprintf(HandoffRepairFmt, Stages[stage].Label, path, "", "")
	}
	return fmt.Sprintf(
		HandoffRepairFmt,
		Stages[stage].Label,
		path,
		strings.Join(schema.Headings, ", "),
		strings.Join(schema.OutcomeEnum(), ", "),
	)
}

func NudgeText(stage int) string {
	return fmt.Sprintf(NudgeFmt, Stages[stage].Label)
}

func EndedWithoutHandoffText(stage int) string {
	return fmt.Sprintf(EndedWithoutHandoffFmt, Stages[stage].Label)
}

const (
	ErrStageSessionClosed = "This stage session is closed. Resume the current MWP stage instead."
	ErrNoSavedHandoff     = "This stage has not saved a handoff yet"
	ErrReadHandoffInvalid = "Expected a nonempty Markdown handoff"
	ErrSaveHandoffInvalid = "Handoff must be nonempty."

	ErrReadNotExist        = "That file does not exist. Check the path; earlier handoffs live under the run's NN_stage/output/ folders."
	ErrReadResearchBlocked = "Research reads repository source through agy_worker; directly readable are the task, run notes, scout results, research.md, and files outside the repository."
	ErrReadStageBlocked    = "Readable here: the task, run notes, earlier stage handoffs, project files (read-only), and files outside the repository."
	ErrListResearchBlocked = "grep, find, and ls in Research only work on paths outside the repository and its parent directories; repository source goes through agy_worker."
	ErrNativeVirtual       = "This is an MWP virtual file. Use mwp_read / mwp_ls / mwp_grep with the same path."

	FollowUpNoteFmt = "\nFollow-up to %s. Its final handoff is in prior.md; resolve references such as \"it\" or \"those\" against it.\n"

	KickoffHeadFmt         = "MWP %s (%s). Read this stage contract: %s. Task: %s%s."
	KickoffPriorHandoffFmt = "; previous handoff: %s"
	KickoffRecoveryFmt     = "Recovery pass: earlier attempts were blocked. Read %s and find a different safe approach that resolves those blockers; do not repeat a rejected approach."
	KickoffPriorRunFmt     = "This continues an earlier run; its findings are in %s."
	KickoffOverridesFmt    = "Operator overrides take precedence over contract defaults: read %s."
	KickoffStoreFmt        = "Run files under %s live in the MWP store; read them with mwp_read / mwp_ls / mwp_grep."
	KickoffKnowledgeFmt    = "The research knowledge map is in %s; search it with mwp_knowledge_search."
	KickoffTail            = "Work autonomously; never wait for the operator. Answer operator questions directly and keep going. If the operator asks to change course (skip ahead, go back, redo a stage, pause, resume, or stop the workflow), call mwp_control. Complete only this stage, then call mwp_handoff with its outcome and stop."
)

var ErrStageClosed = errors.New(ErrStageSessionClosed)
