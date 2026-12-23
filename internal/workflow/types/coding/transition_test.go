package coding

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func TestBlockedWithoutAnImplementerGoesToTheUser(t *testing.T) {
	blocked := workflow.State{Outcome: workflow.OutcomeBlocked}
	noModel := workflow.State{Outcome: workflow.OutcomeBlocked, NoImplementer: true}
	for _, c := range []struct {
		name     string
		stage    int
		saved    workflow.State
		override bool
		want     workflow.TransitionKind
	}{
		{"an approach that cannot work recovers", workflow.StageExecute, blocked, false, workflow.TransitionRecover},
		{"no model to run escalates", workflow.StageExecute, noModel, false, workflow.TransitionEscalate},
		{"the user's word after escalation recovers", workflow.StageExecute, noModel, true, workflow.TransitionRecover},
	} {
		if got := runTransition(c.stage, c.saved, true, c.override).Kind; got != c.want {
			t.Errorf("%s: kind = %v, want %v", c.name, got, c.want)
		}
	}
}
