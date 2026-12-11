package workflow

import (
	"encoding/json"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestObserveUsageFeedsFastExecuteTokens(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	marker := endmin.Marker{ID: "run-AbCdEf", Stage: endmin.StageExecute}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	host.setEntries([]endmin.Entry{{Type: endmin.MarkerType, Data: raw}})
	store, err := endminworkflow.Open(host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SaveState(marker.ID, endminworkflow.State{SessionID: host.SessionID(), Stage: endmin.StageExecute, Fast: true}); err != nil {
		t.Fatal(err)
	}
	host.observe(agent.Event{Type: agent.EventUsage, SessionID: host.SessionID(), Data: acp.UsageUpdate{Size: 128000, Meta: &acp.UsageMeta{PromptTokens: 7, CompletionTokens: 5}}})
	st, err := store.ReadState(marker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.FastTokens != 12 || st.FastContext != 7 {
		t.Fatalf("fast tokens = %d, context = %d, want 12 and 7", st.FastTokens, st.FastContext)
	}
	host.queue.beginPrompt(nil)
	defer host.queue.endPrompt()
	host.observe(agent.Event{Type: agent.EventUsage, SessionID: host.SessionID(), Data: acp.UsageUpdate{Size: 40000, Meta: &acp.UsageMeta{PromptTokens: 32000}}})
	st, err = store.ReadState(marker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !st.FastTripped || st.FastReason != "context reached 32000 tokens, the 32000-token red limit" {
		t.Fatalf("state at 80%% of a 40000-token window = %+v, want a red trip", st)
	}
	host.observe(agent.Event{Type: agent.EventUsage, SessionID: host.SessionID(), Data: acp.UsageUpdate{}})
	host.observe(agent.Event{Type: agent.EventUsage, SessionID: "other", Data: acp.UsageUpdate{Meta: &acp.UsageMeta{PromptTokens: 100}}})
	st, err = store.ReadState(marker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.FastTokens != 32012 {
		t.Fatalf("fast tokens = %d, want usage without meta or from another session ignored", st.FastTokens)
	}
}
