package implement

import "github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"

const (
	ActivityLogFmt           = "\nActivity log: %s"
	ErrImplementerStage      = "implement_worker runs only inside the Execute stage of a workflow."
	ErrRunDifferentDir2      = "This run belongs to a different working directory."
	NoPlanFile               = "(no plan file; follow the instructions)"
	StepBriefPlanFmt         = "\n\nThe other steps are left out. Read the full plan at %s if this step depends on one of them."
	StepBriefEvidenceFmt     = "\n\nRecent evidence from this run:\n%s"
	DetailNoModel            = "noModel"
	NoImplementationModelFmt = "No implementation model is available right now (%s). End Execute with outcome blocked and record this; do not edit code yourself."
	UnsubmittedText          = "The worker stopped without submitting its report."
	PartialReportFmt         = "The worker reached its budget with work remaining.\n%s"
	ProviderSkippedNote      = " Its provider is skipped for later passes, so calling again uses the next model in the chain."
	NoWorkingTreeChanges     = "(no working-tree changes)"
	ImplementerFailedFmt     = "%s did not finish: %s%s Activity log: %s\n\nWorking tree:\n%s"
	LentDoneFmt              = "Done by %s (%d edits); activity log: %s\n\n%s\n\nWorking tree:\n%s%s\n\nThe change is in the project and not committed; /undo takes it back."
	ImplementArtifactFmt     = "Model: %s\n\n%s\n\nWorking tree:\n%s\n"
	ImplementationDoneFmt    = "Implementation by %s (%d edits). Report: %s; activity log: %s\n\nThe report holds what the implementer did and checked and the working tree after it: read it when the review below is not enough.\n\nFollow the reviewer worker’s verdict and run the plan's checks.%s"
	ImplementNextHint        = " Once every plan step is in and verified, call refine_worker once to simplify the complete change."
	RefineNextHint           = " This was the refinement pass: address any reviewer findings before finishing Execute."
	ImplementReviewPrompt    = "Review this complete body of work. Identify missed opportunities for simplicity, and apply them. Reuse code that makes sense to be shared. Remove code that is now dead. Find leftovers from previous attempts. Find shortcuts you took, and do them properly."
	RefineInstructions       = ImplementReviewPrompt + " Inspect the complete change with " + toolloop.GitInspectToolName + " (diff against HEAD and status, including new files). Stay within the files this run touched, except to delete code only this change left unused; keep behaviour unchanged, then run the plan's checks. Changes the run did not make, such as uncommitted edits that were there before it started, are the user's: never revert, restore or reformat them. " + TestUsefulnessRule + " Apply that to the tests this run added or changed and delete the clearly useless ones. Hold the tests you keep to this: " + TestWritingRule + " Hold the code to the rules you were given, and remove what breaks them: comments that restate the code, single-use wrappers, needless nesting, names that say nothing, unrelated edits. If nothing needs changing, make no edits and say so."
	RefineFocusFmt           = "\n\nFocus:\n%s"
	MaxTurnsAdvice           = "The worker stopped without producing a valid submission even after being asked to wrap up. Its log shows how far it got; dispatch the remaining work as a narrower follow-up rather than the same prompt."
)
