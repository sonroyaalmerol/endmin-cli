package engine

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func (e *Engine) refusal(marker spec.Marker, tool, problem string) string {
	if !workflow.IsRefusal(problem) {
		return problem
	}
	allowed := workflow.SortedTools(e.host.Active())
	return workflow.RefusalText(problem, workflow.StageName(marker.Stage), allowed, workflow.NextStep(tool, marker.Stage, allowed))
}

func (e *Engine) runRefusal(marker spec.Marker, problem string) string {
	if !workflow.IsRefusal(problem) {
		return problem
	}
	allowed := workflow.SortedTools(e.host.Active())
	return workflow.RefusalText(problem, workflow.StageName(marker.Stage), allowed, workflow.NextRunFiles(marker.ID))
}

func (e *Engine) preExecuteBlock(marker spec.Marker, tool string) *workflow.Block {
	return &workflow.Block{Block: true, Reason: e.refusal(marker, tool, workflow.ErrPreExecuteToolBlocked)}
}
