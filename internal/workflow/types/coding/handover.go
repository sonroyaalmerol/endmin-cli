package coding

import (
	"context"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

const (
	handoverTask   = 1500
	handoverReport = 3000
)

// Handover says what the session's run is about, how far it got and what its
// last stage handed on, with where its files are, for the workflow the user
// moves to.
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
	b.Addf("Coding run %s, in %s. ", marker.ID, run)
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
	for stage := workflow.StageExecute; stage >= workflow.StageResearch; stage-- {
		report, err := e.store.ReadFile(e.store.ArtifactPath(marker.ID, stage))
		if err != nil {
			continue
		}
		b.Addf("What its %s stage handed on (%s):\n%s\n", workflow.StageName(stage), e.store.ArtifactPath(marker.ID, stage), base.Clip(strings.TrimSpace(string(report)), handoverReport))
		break
	}
	return strings.TrimSpace(b.String())
}
