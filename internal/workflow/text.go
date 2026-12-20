package workflow

import (
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"strings"
)

const (
	StatusKey = "workflow"

	ErrOutcomeInvalid        = "outcome must be exactly one of: advance, fast, done, blocked"
	ErrExecuteNeedsImplement = "Execute changes go through implement_worker. Delegate the plan to it, then follow the reviewer worker’s findings and run the checks. If no implementation model is available, use outcome blocked."
	ErrFastResearchOnly      = "Only Research can use outcome fast. Use advance, done, or blocked as the stage allows."
	ErrFastDisabled          = "Fast is not allowed in a recovery pass that follows a tripped fast path; use advance."
	ErrFastTrippedFmt        = "The fast Execute path was stopped; the workflow is returning to %s, so this handoff is not accepted. End the turn, or use workflow_control jump with a brief that lists what was changed and what remains."
	ErrFastBreakerFmt        = "The fast path was stopped (%s) and the workflow is returning to %s; stop now and end your turn. A stop report at %s records the reason, the working-tree changes and what remains; if you call workflow_control jump to design or plan, only add your own judgment on the partial edits."
	ErrFastWarnFmt           = "The fast path is in the red zone (%s). Call workflow_control jump to %s with a brief that lists what was changed and what remains, then end the turn."
	ErrFastYellowFmt         = "The fast path is in the yellow zone (%s). Summarize completed steps, verified facts, modified paths and blockers in execution.md, use only targeted slices from now on, and finish or hand off before red."
	FastStopBriefFmt         = "The fast Execute path was stopped (%s). Read %s first: it records why, what already changed in the working tree and what remains; the seeded plan.md from the fast Research handoff is a starting point, not a decision."
	NotifyFastBreakerFmt     = "The fast Execute path tripped its breaker (%s); the workflow is returning to %s. Code tools are blocked; stop the fast work and end the turn."
	NotifyFastWarnFmt        = "The fast Execute path exceeded its limits (%s); call workflow_control jump to %s with a brief that lists what changed and what remains."
	NotifyFastYellowFmt      = "The fast Execute path is in the yellow zone (%s); it must summarize its state in execution.md and finish or hand off before red."
	ErrScopeDriftFmt         = "You have left the %s stage contract: %s Return to the work this stage allows, or hand off with a valid outcome."
	NotifyScopeDriftFmt      = "Scope drift in %s: %s"
	ErrMidStageCannotEnd     = "Design and Plan cannot end the run. Use outcome advance, or blocked with the evidence for a recovery pass."
	ErrHandoffBudget         = "Handoff rejected 5 times this turn. Stop retrying; record the blocking evidence in the handoff and use outcome blocked."

	HandoffRejectedHead    = "The handoff was not saved; fix every problem below:"
	HandoffRejectedTailFmt = "Required ## headings: %s. Allowed outcomes: %s. Save %s and call workflow_handoff again (attempt %d of %d)."
	HandoffRepairFmt       = "The %s stage has no accepted handoff yet. Write %s with these ## headings, each with real content: %s. Allowed outcomes: %s. Then call workflow_handoff with that markdown; it is validated against the stage's Output contract."

	ErrAdhocBudget = "The last workflow run finished and this request already changes more than 3 files. Substantial work goes through Endmin: call workflow_start with a self-contained task, the fitting entry stage (execute when the change is concrete) and context from the finished run, or stop and ask the operator. Small localized fixes stay allowed."

	ErrJumpCurrentStage = "That is the current stage; keep working here instead."
	ErrJumpNeedsTarget  = "Jump needs a target stage."
	JumpNeedsBriefFmt   = "Skipping ahead needs a brief: write what %s should rely on (findings, decisions, the plan) so it replaces the skipped handoffs."

	ErrExecuteWorkerReview   = "In Execute a reviewer worker automatically checks each pass. discover_worker is only for quick read-only exploration of committed source here."
	ErrWorkerResearchOnly    = "Use the worker only for this run's Research discovery."
	ErrScoutCapFmt           = "This run already used %d scout passes, the cap for one Research visit. Write the Research handoff from the evidence you have; name any gap in it instead of dispatching another scout."
	ErrScoutFailCapFmt       = "%d worker dispatches failed this stage. Stop dispatching; hand off with what you have (outcome blocked naming what Research must still establish if evidence is insufficient)."
	ImplementBudgetFmt       = "\n\nImplementation passes used: %d of %d."
	ErrRefineCapFmt          = "refine_worker limit reached (%d passes). The change has been refined; verify the tree and end Execute."
	ErrImplementCapFmt       = "implement_worker limit reached (%d passes / %d consecutive failures). Stop dispatching; verify the tree and end Execute (blocked with evidence if not converged)."
	ErrImplementWorkerStage  = "The implementation worker runs only in Execute."
	ErrExecuteDirectWrite    = "In Execute you orchestrate: send code changes to implement_worker with precise instructions, then verify. You may write only the run's notes such as execution.md."
	ErrPreExecuteToolBlocked = "That tool is not available before Execute"
	ErrRunUnderWay           = "A run is under way: finish or close it before you start another"

	StatusStageFmt       = "Endmin %s: %s"
	StatusPausedAfterFmt = "Endmin %s: paused after %s"
	StatusCompleteFmt    = "Endmin %s: complete"
	StatusEscalatedFmt   = "Endmin %s: needs operator guidance"
	StatusClosedFmt      = "Endmin %s: closed; chat freely"

	EndedWithoutHandoffFmt = "Endmin %s ended without a handoff. Your next message continues it."

	NotifyTurnInterrupted       = "The autonomous workflow stopped because the turn was interrupted. Your next message continues it."
	NotifyHaltWithoutHandoffFmt = "The workflow halted after a recovery pass without an accepted handoff: %s. Your next message is kept as guidance for every later stage and continues the run."
	NotifyAutoStartResearch     = "Opening a fresh Endmin Research session."
	NotifyContinueRunFmt        = "Continuing %s in a fresh Endmin Design session from its Research findings."
	// ContinueTaskFmt is the task of a run that takes a finished Research
	// on to Design: what the operator just said, then what that run was for.
	ContinueTaskFmt = "%s\n\nThis continues %s, whose task was:\n\n%s\n\nIts Research handoff is the previous handoff; it holds the findings this request refers to."
	NotifyVerdictHaltFmt        = "The workflow halted on the classifier verdict: %s"
	NotifyNoStageInSession      = "No workflow stage in this session."
	NotifyNoPrimaryModel        = "No primary model is selected. Choose a model with /model; your next message starts the stage."
	NotifyStageStillRunning     = "This stage is still running. Message it to steer it, or start the new task after it finishes."
	NotifyUsageWorkflow         = "Usage: /workflow <task>"

	ReviseHeadFmt = "The %s stage output needs revision: %s"
	ReviseNoteFmt = "- (revise %s) %s\n"

	CmdWorkflowDesc      = "Start a durable workflow in a fresh Research session"
	CmdWorkflowBeginDesc = "Start a pending stage with the inherited primary model"
	CmdWorkflowNextDesc  = "Apply the saved stage outcome now (used automatically between stages)"

	ToolWorkflowStartLabel   = "Start coding workflow"
	ToolWorkflowStartDesc    = "Start the autonomous workflow for a substantial coding request (including follow-ups like 'fix it' after an audit) once this turn settles. Choose the entry stage from what the user asked and what is already known: research when facts are missing (default), design when findings exist and the user wants a fix or approach chosen, plan when the approach is decided, execute when the change is concrete enough to implement now. Pass a self-contained task, never secrets or the transcript. For stages after research, pass context with the findings/decisions that stage relies on. Do not use for questions or small fixes."
	ToolWorkflowControlLabel = "Change workflow course"
	ToolWorkflowControlDesc  = "Act on the operator's natural-language request to change the workflow: jump to a stage (skip ahead or go back/redo), pause after this stage, resume, or stop the workflow entirely. Only call this when the operator asked for it."
	ToolWorkflowHandoffLabel = "Save workflow handoff"
	ToolWorkflowHandoffDesc  = "Save the Markdown handoff for the active workflow stage and choose its outcome. endmin continues automatically: advance opens the next stage, fast (Research only) skips Design and Plan and opens Execute with the handoff's ## Plan, done ends the run (Research audit-only or finished Execute), blocked sends the evidence back to a recovery Research pass."
)

func JumpNeedsBriefText(stage int) string {
	return fmt.Sprintf(JumpNeedsBriefFmt, Stages[stage].Label)
}

func StatusStage(id string, stage int) string {
	return fmt.Sprintf(StatusStageFmt, id, Stages[stage].Label)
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
	schema, ok := spec.LookupSchema(spec.StageID(Stages[stage].Name))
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

func EndedWithoutHandoffText(stage int) string {
	return fmt.Sprintf(EndedWithoutHandoffFmt, Stages[stage].Label)
}

const (
	ErrStageSessionClosed = "This stage session is closed. Resume the current workflow stage instead."
	ErrNoSavedHandoff     = "This stage has not saved a handoff yet"
	ErrReadHandoffInvalid = "Expected a nonempty Markdown handoff"

	ErrReadNotExist         = "That file does not exist. Check the path, or read earlier handoffs with workflow_handoff_read by stage name."
	ErrWorkspaceNotExistFmt = "No such file in the workspace: %s. Find it with glob_files or grep_search."
	ErrRunNotExistFmt       = "No such file: %s. Check the path, or read earlier handoffs with workflow_handoff_read by stage name."
	ErrReadResearchBlocked  = "Research reads the project and its own run, not .git or other runs"
	ErrReadRunBookkeeping   = "That file is endmin's own bookkeeping for this run, not for reading. Read the task, the notes and the handoffs: the .md files workflow_ls lists, or workflow_handoff_read by stage name"
	ErrReadStageBlocked     = "That path is not readable in this stage; readable are the task, run notes, earlier handoffs and project files"
	ErrListResearchBlocked  = "Research lists the project and paths outside it, not .git, the harness files or a whole parent of the project"
	ErrNativeVirtual        = "This is a workflow virtual file. Use workflow_read / workflow_ls / workflow_grep with the same path."

	NextResearchHandoff = "read the research handoff with workflow_handoff_read stage research"
	NextNoRun           = "no workflow run is open; work with the tools listed, or start a run with workflow_start for staged work"
	NextUseAllowed      = "work with the tools listed"
	NextExecuteWrites   = "writes happen in Execute; record the intended change in your handoff"
	NextRunFilesFmt     = "read this run's files with workflow_read runs/%s/01_research/output/"

	KickoffHeadFmt         = "Endmin %s (%s). What the stage starts from is below, whole: %s. Work from it, and do not read it again with a tool."
	KickoffFirstFmt        = "its contract and the task"
	KickoffPriorHandoffFmt = "its contract, the task and the previous handoff"
	KickoffRecoveryFmt     = "Recovery pass: earlier attempts were blocked. Their notes are below: find a different safe approach that resolves those blockers; do not repeat a rejected approach."
	KickoffFastStopFmt     = "The fast Execute path was stopped before finishing; its note below records why, what was already changed in the working tree, and what remains."
	KickoffRedoFmt         = "This stage is done again; why, and what to change, is below. Earlier handoffs of later stages are superseded."
	KickoffOverridesFmt    = "Operator overrides take precedence over contract defaults; they are below."
	KickoffEarlierRunFmt   = "The task follows up an earlier run in this conversation; that run's last handoff is below. Resolve references such as \"it\", \"those\" or \"the rest\" against it, and verify what it claims before you rely on it."
	// KickoffFileFmt holds a file the stage starts from: what it is, where it
	// is kept, and what it says.
	KickoffFileFmt     = "\n\n<%s path=\"%s\">\n%s\n</%s>"
	KickoffStoreFmt    = "Run files under %s live in the workflow store; read them with workflow_read / workflow_ls / workflow_grep."
	KickoffOutcomesFmt = "Allowed workflow_handoff outcomes for this stage: %s."
	KickoffMemoryFmt   = "Persistent memory already lists %d rules for this repository (%s); read a topic with memory_read before working in its area."
	KickoffTail        = "Work autonomously; never wait for the operator. Answer operator questions directly and keep going. If the operator asks to change course (skip ahead, go back, redo a stage, pause, resume, or stop the workflow), call workflow_control. Complete only this stage, then call workflow_handoff with its outcome and stop."
)

var ErrStageClosed = errors.New(ErrStageSessionClosed)
