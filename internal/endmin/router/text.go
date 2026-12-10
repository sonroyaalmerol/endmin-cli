package router

import (
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/skills"
)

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

	SkillsSystemHeader            = "Pick the installed skills that help with the task in `prompt`. Reply JSON only: {\"s\":[<indices>]} with the indices that apply, or [] when none apply. Indices refer to the numbered skills below."
	SkillsCandidateFmt            = "%d. %s: %s"
	SkillsCandidateNoDescFmt      = "%d. %s"
	SkillsQuestionInstructionsFmt = "Judge whether this installed skill helps with the task: %s: %s"
	SkillsQuestionNoDescFmt       = "Judge whether this installed skill helps with the task: %s"
	SkillsQuestionTrue            = "It helps with the task"
	SkillsQuestionFalse           = "It does not help with the task"
)

func SkillsSystemPrompt(cands []skills.Skill) string {
	lines := make([]string, 0, len(cands)+1)
	lines = append(lines, SkillsSystemHeader)
	for i, skill := range cands {
		if skill.Description == "" {
			lines = append(lines, fmt.Sprintf(SkillsCandidateNoDescFmt, i, skill.Name))
			continue
		}
		lines = append(lines, fmt.Sprintf(SkillsCandidateFmt, i, skill.Name, skill.Description))
	}
	return strings.Join(lines, "\n")
}
