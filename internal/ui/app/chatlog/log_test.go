package chatlog

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/toolview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func TestATaskListKeepsCountUntilEveryTaskIsDone(t *testing.T) {
	var last view.Node
	log := New(func(p view.Patch) {
		if len(p.Nodes) > 0 && p.Nodes[0].Class == ClassPlan {
			last = p.Nodes[0]
		}
	})
	at := time.UnixMilli(1_000_000)
	log.ApplyPlan([]toolview.PlanEntry{{Content: "read", Status: planCompleted}, {Content: "write", Status: planInProgress}, {Content: "test"}}, at)
	if last.State != view.Running || last.Detail != "1 of 3 done" {
		t.Fatalf("plan = %s %q, want running with 1 of 3 done", last.State, last.Detail)
	}
	if got := []view.State{last.Children[0].State, last.Children[1].State, last.Children[2].State}; got[0] != view.Done || got[1] != view.Running || got[2] != view.Still {
		t.Fatalf("task states = %v, want done, running, still", got)
	}
	id := last.ID
	log.ApplyPlan([]toolview.PlanEntry{{Content: "read", Status: planCompleted}, {Content: "write", Status: planCompleted}, {Content: "test", Status: planCompleted}}, at.Add(30*time.Second))
	if last.ID != id || last.State != view.Done || last.Took != 30_000 {
		t.Fatalf("plan = %s %s took %d, want %s done in 30000", last.ID, last.State, last.Took, id)
	}
}

func TestATaskListStopsTurningWhenTheTurnEnds(t *testing.T) {
	var last view.Node
	log := New(func(p view.Patch) {
		if len(p.Nodes) > 0 && p.Nodes[0].Class == ClassPlan {
			last = p.Nodes[0]
		}
	})
	log.ApplyPlan([]toolview.PlanEntry{{Content: "write", Status: planInProgress}}, time.Time{})
	log.FinishTurn()
	if last.State == view.Running || last.Children[0].State == view.Running {
		t.Fatalf("plan still turns after the turn: %+v", last)
	}
}
