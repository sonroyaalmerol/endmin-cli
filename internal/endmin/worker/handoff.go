package worker

import (
	"context"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"slices"
	"strings"
)

const (
	agyRepairs       = 2
	agyOutcomePrefix = "OUTCOME:"
)

func AgyContract(schema spec.Schema) string {
	headings := "no headings are required"
	if len(schema.Headings) > 0 {
		headings = "`## " + strings.Join(schema.Headings, "`, `## ") + "`"
	}
	return fmt.Sprintf(
		AgyContractFmt,
		schema.Name,
		headings,
		strings.Join(schema.OutcomeEnum(), ", "),
	)
}

func ParseAgyHandoff(text string, stage spec.StageID, schema spec.Schema) (spec.StageOutput, []spec.Violation) {
	lines := strings.Split(strings.TrimRight(text, "\r\n"), "\n")
	outcome := spec.Outcome("")
	end := len(lines)
	for index, line := range slices.Backward(lines) {
		line := strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, agyOutcomePrefix); ok {
			outcome = spec.Outcome(strings.ToLower(strings.TrimSpace(rest)))
			end = index
		}
		break
	}
	output := spec.StageOutput{Stage: stage, Outcome: outcome, Markdown: strings.TrimSpace(strings.Join(lines[:end], "\n"))}
	return output, schema.Validate(output)
}

func HandoffViolationText(violations []spec.Violation) string {
	lines := make([]string, 0, len(violations))
	for _, violation := range violations {
		lines = append(lines, "- "+violation.Detail)
	}
	return strings.Join(lines, "\n")
}

func RunAgyHandoff(ctx context.Context, runner Runner, args func(prompt string) []string, prompt string, stage spec.StageID, schema spec.Schema, opts RunOpts, onLine func(string)) (spec.StageOutput, Result, error) {
	var violations []spec.Violation
	for attempt := 0; ; attempt++ {
		col := &agyCollector{}
		streamed := func(line string) {
			col.line(line)
			if onLine != nil {
				onLine(line)
			}
		}
		text := prompt + "\n\n" + AgyContract(schema)
		if len(violations) > 0 {
			text += AgyRepairFmt + HandoffViolationText(violations)
		}
		result, err := runner.Run(ctx, "agy", args(text), opts, streamed)
		if err != nil {
			return spec.StageOutput{}, result, err
		}
		if result.Killed || result.Code != 0 {
			return spec.StageOutput{}, result, nil
		}
		col.fromStdout(result.Stdout)
		response, ok := col.final["response"].(string)
		if col.malformed || col.final["status"] != "SUCCESS" || !ok || strings.TrimSpace(response) == "" {
			diagnostic := str(col.final["short_error"])
			if diagnostic == "" {
				diagnostic = result.Stderr
			}
			if diagnostic == "" {
				diagnostic = ErrAgyNoResult
			}
			result.Code = 1
			result.Stderr = diagnostic
			return spec.StageOutput{}, result, nil
		}
		output, found := ParseAgyHandoff(response, stage, schema)
		if len(found) == 0 {
			return output, result, nil
		}
		if attempt >= agyRepairs {
			return spec.StageOutput{}, result, fmt.Errorf("%w: %s", spec.ErrInvalidOutput, HandoffViolationText(found))
		}
		violations = found
		result.Stdout = ""
	}
}
