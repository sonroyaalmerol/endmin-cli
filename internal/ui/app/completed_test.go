package app

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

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
	must.Equal(t, s.scr.Slots[view.Log][0].State, view.Done)
}
