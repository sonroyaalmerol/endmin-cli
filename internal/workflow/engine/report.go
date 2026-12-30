package engine

import (
	"context"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

const (
	handoverTask   = 1500
	handoverReport = 3000
)

// lastHandoff is the handoff a finished run ended on.
func (e *Engine) lastHandoff(id string) (string, bool) {
	saved, err := e.store.ReadState(id)
	if err != nil || !e.flow.Valid(saved.Stage) {
		return "", false
	}
	for stage := saved.Stage; stage >= 0; stage-- {
		if _, markdown, err := e.store.ReadHandoff(id, stage); err == nil {
			return markdown, true
		}
	}
	return "", false
}

func (e *Engine) Handover(context.Context) string {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return ""
	}
	state, err := e.store.ReadState(marker.ID)
	if err != nil {
		return ""
	}
	run := e.store.RunDir(marker.ID)
	var b base.TextBuffer
	b.Addf("%s run %s, in %s. ", e.cfg.Title, marker.ID, run)
	switch {
	case state.Completed && !state.Cancelled:
		b.Add("It was finished.\n")
	case state.Cancelled:
		b.Add("It was stopped.\n")
	default:
		b.Addf("It was stopped in its %s stage when the user moved on; its files keep what it did.\n", workflow.StageName(state.Stage))
	}
	if task, err := e.store.ReadFile(run + "/task.md"); err == nil {
		b.Addf("Task:\n%s\n", base.Clip(strings.TrimSpace(string(task)), handoverTask))
	}
	for stage := len(e.flow.Stages()) - 1; stage >= 0; stage-- {
		report, err := e.store.ReadFile(e.store.ArtifactPath(marker.ID, stage))
		if err != nil {
			continue
		}
		b.Addf("What its %s stage handed on (%s):\n%s\n", workflow.StageName(stage), e.store.ArtifactPath(marker.ID, stage), base.Clip(strings.TrimSpace(string(report)), handoverReport))
		break
	}
	return strings.TrimSpace(b.String())
}

func (e *Engine) WorkingContext(ctx context.Context, steered []working.Correction) (string, error) {
	marker, live := e.LiveMarker()
	if !live {
		return "", nil
	}
	input := e.hooks.WorkingInput(ctx, marker.ID)
	input.Steered = steered
	input.RemainingTokens = e.remainingTokens.Load()
	return e.store.WorkingContext(marker.ID, input)
}

func (e *Engine) StageAttempt() int {
	marker, live := e.LiveMarker()
	if !live {
		return 0
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil {
		return 0
	}
	return saved.Attempt
}
