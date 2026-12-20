package core

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
)

func TestARestoredRunIsActiveWhenItLastWorkedNotWhenItWasRestored(t *testing.T) {
	worked := time.Date(2026, 12, 17, 20, 12, 0, 0, time.UTC)
	restored := worked.Add(26 * time.Hour)
	r := &Run{info: RunInfo{Started: worked.Add(-time.Hour)}}
	r.history.Seed(runs.HistoryRead{Events: []Event{
		{Type: string(EventUserMessage), Time: worked.Add(-time.Minute), Seq: 1},
		{Type: string(agent.EventTurnEnd), Time: worked, Seq: 2},
		{Type: "session_start", Time: restored, Seq: 3},
		{Type: "model_update", Time: restored, Seq: 4},
	}, Seq: 4, LastActive: worked})
	if got := r.LastActive(); !got.Equal(worked) {
		t.Fatalf("LastActive = %v, want %v", got, worked)
	}
	if got := (&Run{info: RunInfo{Started: worked}}).LastActive(); !got.Equal(worked) {
		t.Fatalf("a run that never worked: LastActive = %v, want when it started", got)
	}
}
