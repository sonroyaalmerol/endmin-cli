package core

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
)

func TestARestoredRunIsActiveWhenItLastWorkedNotWhenItWasRestored(t *testing.T) {
	worked := time.Date(2026, 12, 17, 20, 12, 0, 0, time.UTC)
	restored := worked.Add(26 * time.Hour)
	r := &Run{info: RunInfo{Started: worked.Add(-time.Hour)}}
	r.history.Seed(runs.HistoryRead{Seq: 2, LastActive: worked})
	bus := pubsub.New[Event](0)
	r.history.Publish(Event{Type: "session_start", Time: restored}, bus, true)
	r.history.Publish(Event{Type: "model_update", Time: restored}, bus, true)
	if got := r.LastActive(); !got.Equal(worked) {
		t.Fatalf("LastActive = %v, want %v", got, worked)
	}
	if got := (&Run{info: RunInfo{Started: worked}}).LastActive(); !got.Equal(worked) {
		t.Fatalf("a run that never worked: LastActive = %v, want when it started", got)
	}
}
