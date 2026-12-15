package llm

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"strings"
)

const (
	judgeMaxTokens   = 300
	judgeTaskChars   = 2000
	judgeOutputChars = 6000
	judgeRetention   = "short"

	contractChars = 2000
	summaryChars  = 12000

	promptTailChars = 300
	promptEllipsis  = "\n...\n"
)

const ScopeSystemPrompt = `You judge whether the saved output of one stage of a staged engineering workflow conforms to the stage contract and fits the task. Do not rewrite the output.
The stage contract names what the stage must produce; the recorded outcome says how the stage ended.
Reply with exactly one verdict from this closed set:
accept: the output conforms to the stage contract and fits the task; the stage's recorded outcome decides what happens next.
revise: the output does not conform to the stage contract or does not fit the task; the same stage must be redone and the reason states what to fix.
recover: the premise is wrong, so the work must restart from research; the reason states why.
halt: the work cannot continue; the reason states the blocker.
Reply JSON only: {"verdict":"accept|revise|recover|halt","reason":"<at most 280 characters>"}`

const ScopeTurnSystemPrompt = `You judge whether the agent of one stage of a staged engineering workflow is still working inside its stage contract. The contract names the work this stage allows and the artifact it saves; the activity summary lists the agent's recent tool calls.
Drift is work that belongs to another stage: Research, Design or Plan editing project source files, or Execute redesigning or replanning instead of carrying out the plan. Reading, searching, listing and read-only checks are never drift.
Reply JSON only: {"inScope":true|false,"reason":"<at most 280 characters>"}. Use inScope false only for drift, and then the reason names the work the agent left.`

const verdictSchema = `{"type":"object","additionalProperties":false,"required":["verdict","reason"],"properties":{"verdict":{"type":"string","enum":["accept","revise","recover","halt"]},"reason":{"type":"string","minLength":1,"maxLength":280}}}`

const turnSchema = `{"type":"object","additionalProperties":false,"required":["inScope","reason"],"properties":{"inScope":{"type":"boolean"},"reason":{"type":"string","minLength":1,"maxLength":280}}}`

func content(task string, o spec.StageOutput) string {
	parts := []string{
		"Task:\n" + ScopeTruncatePrompt(strings.TrimSpace(task), judgeTaskChars),
		"Stage: " + string(o.Stage),
		"Recorded outcome: " + string(o.Outcome),
		"Output:\n" + ScopeTruncatePrompt(o.Markdown, judgeOutputChars),
	}
	return strings.Join(parts, "\n\n")
}

func turnContent(stage, contract, summary string) string {
	parts := []string{
		"Stage: " + stage,
		"Stage contract:\n" + ScopeTruncatePrompt(strings.TrimSpace(contract), contractChars),
		"Recent agent tool calls:\n" + ScopeTruncatePrompt(strings.TrimSpace(summary), summaryChars),
	}
	return strings.Join(parts, "\n\n")
}

func ScopeTruncatePrompt(prompt string, maxChars int) string {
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
