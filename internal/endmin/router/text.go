package router

const (
	DetailGeminiCheckUnavailable = "Gemini quota check unavailable"
	DetailEveryProviderSkipped   = "every implementer provider is skipped after a quota failure; call again after its quota resets"
	DetailNoEligibleImplementer  = "no eligible implementer model"

	ImplementerPromptRole            = "You are the implementation worker for an autonomous coding workflow. An orchestrator reviews your result."
	ImplementerPromptRules           = "Implement the plan in this repository: edit files, then run the plan's checks and fix failures you caused. Follow the repository's conventions. Do not commit, push, or switch branches unless the task says so. Do not touch unrelated files or revert changes you did not make."
	ImplementerPromptTaskFmt         = "Task:\n%s"
	ImplementerPromptPlanFmt         = "Plan:\n%s"
	ImplementerPromptInstructionsFmt = "Orchestrator instructions (these take precedence for this pass):\n%s"
	ImplementerPromptDirect          = "Make the changes directly: do not write a plan document, ask for approval, or start subagents, background tasks, or timers."
	ImplementerPromptReport          = "Finish with a concise report (at most 400 words): files changed, checks run with results, deviations from the plan and why, and anything unfinished or uncertain. Do not claim checks you did not run."
)
