package app

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/toolview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func TestCompletedToolWithoutStartStaysDone(t *testing.T) {
	var s screen
	s.init()
	log := NewLog(s.patch)
	log.ApplyTool(toolview.ToolCall{ToolCallID: "one", Status: acp.ToolStatusCompleted}, time.Now())
	log.EndUnfinished(time.Now())
	if got := s.scr.Slots[view.Log][0].State; got != view.Done {
		t.Fatalf("completed tool became %v", got)
	}
}
