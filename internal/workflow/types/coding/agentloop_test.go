package coding_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// agentLoop stands in for the host's agent processes: a worker on an agy model
// shows up in runner as a call to agy with the model and the prompt, and the
// call's result is what the worker submitted.
func agentLoop(runner adapter.Runner) adapter.AgentLoop {
	return func(ctx context.Context, model string, loop *toolloop.Loop) (spec.StageOutput, error) {
		schema, ok := spec.LookupSchema(loop.Stage)
		if !ok {
			return spec.StageOutput{}, spec.ErrUnknownStage
		}
		prompt := loop.Prompt + "\n\nStage contract for the " + schema.Name + " schema"
		result, err := runner.Run(ctx, "agy", []string{"--model", spec.AntigravityID(model), prompt}, adapter.RunOpts{Cwd: loop.Workspace}, nil)
		switch {
		case err != nil:
			return spec.StageOutput{}, err
		case result.Killed:
			return spec.StageOutput{}, context.DeadlineExceeded
		case result.Code != 0:
			return spec.StageOutput{}, errors.New(result.Stderr)
		}
		var event struct {
			Result struct {
				Response string `json:"response"`
			} `json:"result"`
		}
		lines := strings.Split(strings.TrimSpace(result.Stdout), "\n")
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &event); err != nil {
			return spec.StageOutput{}, err
		}
		markdown, outcome, _ := strings.Cut(event.Result.Response, "OUTCOME:")
		output := spec.StageOutput{Stage: loop.Stage, Markdown: strings.TrimSpace(markdown), Outcome: spec.Outcome(strings.TrimSpace(outcome))}
		if loop.Stage == spec.StageReview && output.Outcome == spec.OutcomeApprove {
			for _, tool := range loop.Tools {
				if tool.Name == "review_diff" {
					page, err := tool.Run(ctx, json.RawMessage(`{"offset":1}`))
					if err != nil {
						return spec.StageOutput{}, err
					}
					if loop.OnDelivered != nil {
						loop.OnDelivered(llm.ToolCall{Name: tool.Name}, page)
					}
					path, _, _ := strings.Cut(strings.TrimSpace(page), "\n")
					output.Markdown += "\nChecked changes in " + path
				}
			}
		}
		if violations := schema.Validate(output); len(violations) > 0 {
			return spec.StageOutput{}, spec.ErrInvalidOutput
		}
		return output, nil
	}
}
