package worker

import (
	"fmt"
	"strings"
)

const (
	implementerPromptRole            = "You are the implementation worker for an autonomous coding workflow. An orchestrator reviews your result."
	implementerPromptRules           = "Implement only the scope assigned in the Orchestrator instructions for this pass: edit files, then run the checks that scope names and fix failures you caused. The attached plan is context only: leave unassigned plan steps untouched. Follow the repository's conventions. Do not commit, push, or switch branches unless the task says so. Do not touch unrelated files or revert changes you did not make."
	implementerPromptTaskFmt         = "Task:\n%s"
	implementerPromptPlanFmt         = "Plan (context only; implement only the step or fix assigned in Orchestrator instructions below):\n%s"
	implementerPromptInstructionsFmt = "Orchestrator instructions (these take precedence for this pass):\n%s"
	implementerPromptDirect          = "Make the changes directly: do not write a plan document, ask for approval, or start subagents, background tasks, or timers."
	implementerPromptReport          = "Finish with a concise report (at most 400 words): files changed, checks run with results, deviations from the plan and why, and anything unfinished or uncertain. Do not claim checks you did not run."
)

func ImplementerPrompt(task, plan, instructions string) string {
	parts := []string{
		implementerPromptRole,
		implementerPromptRules,
		fmt.Sprintf(implementerPromptTaskFmt, strings.TrimSpace(task)),
		fmt.Sprintf(implementerPromptPlanFmt, strings.TrimSpace(plan)),
		fmt.Sprintf(implementerPromptInstructionsFmt, strings.TrimSpace(instructions)),
		implementerPromptDirect,
		implementerPromptReport,
	}
	return strings.Join(parts, "\n\n")
}
