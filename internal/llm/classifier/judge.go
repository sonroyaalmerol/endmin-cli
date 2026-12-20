package classifier

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	judgeTaskChars   = 2000
	judgeOutputChars = 6000
	judgeRetention   = "short"

	contractChars = 2000
	summaryChars  = 12000

	promptTailChars = 300
	promptEllipsis  = "\n...\n"
)

func content(task string, o spec.StageOutput) string {
	parts := []string{
		"Task:\n" + truncatePrompt(strings.TrimSpace(task), judgeTaskChars),
		"Stage: " + string(o.Stage),
		"Recorded outcome: " + string(o.Outcome),
		"Output:\n" + truncatePrompt(o.Markdown, judgeOutputChars),
	}
	return strings.Join(parts, "\n\n")
}

func turnContent(stage, contract, summary string) string {
	parts := []string{
		"Stage: " + stage,
		"Stage contract:\n" + truncatePrompt(strings.TrimSpace(contract), contractChars),
		"Recent agent tool calls:\n" + truncatePrompt(strings.TrimSpace(summary), summaryChars),
	}
	return strings.Join(parts, "\n\n")
}

func truncatePrompt(prompt string, maxChars int) string {
	runes := []rune(prompt)
	if maxChars <= 0 || len(runes) <= maxChars {
		return prompt
	}
	ellipsis := []rune(promptEllipsis)
	if maxChars <= promptTailChars+len(ellipsis) {
		return string(runes[:maxChars])
	}
	head := maxChars - promptTailChars - len(ellipsis)
	return string(runes[:head]) + promptEllipsis + string(runes[len(runes)-promptTailChars:])
}

var judgeAbout = prompt.New("classifier/judgeAbout", `You judge whether the saved output of one stage of a staged engineering workflow conforms to the stage contract and fits the task. Do not rewrite the output.
The stage contract names what the stage must produce; the recorded outcome says how the stage ended and decides what happens after an output that is accepted.
The reason of a revision states what to fix, that of a recovery why the premise is wrong, and that of a halt what blocks the work.`)

var turnAbout = prompt.New("classifier/turnAbout", `You judge whether the agent of one stage of a staged engineering workflow is still working inside its stage contract. The contract names the work this stage allows and the artifact it saves; the activity summary lists the agent's recent tool calls.
Drift is work that belongs to another stage: Research, Design or Plan editing project source files, or Execute redesigning or replanning instead of carrying out the plan. Reading, searching, listing and read-only checks are never drift. During Execute, profiling, debugging, running tests, delegating implementation and addressing review findings are part of carrying out the plan. Require evidence of a different stage’s work before declaring drift. A clipped argument is not evidence. The reason of a drift names the work the agent left.`)
