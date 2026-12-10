package engine_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func TestStagePreset(t *testing.T) {
	for _, provider := range []string{"deepseek", "anthropic"} {
		t.Run(provider, func(t *testing.T) {
			e := newEnv(t)
			id := "deepseek-reasoner"
			if provider == "anthropic" {
				id = "claude"
			}
			e.fake.SetCurrentModel(&ports.Current{Provider: provider, ID: id})
			p := endmintest.TestPrefs().PresetFor(provider, id)
			_, err := e.execute("workflow_start", `{"stage":" Design ","task":"task","context":"findings"}`)
			if provider == "anthropic" {
				if err == nil {
					t.Fatal("accepted padded stage")
				}
				_, err = e.execute("workflow_start", `{"stage":"design","task":"task","context":"findings"}`)
			}
			must(t, err)
			e.settle()
			must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
			e.beginStage()
			run := e.runID()
			tail := strings.Join(append([]string{workflow.KickoffTail}, p.KickoffExtra...), " ")
			if !strings.HasSuffix(e.lastMessage().Text, tail) {
				t.Fatal(e.lastMessage())
			}
			base := len(e.messages())
			wantNudges := 2
			wantText := e.repairMessage()
			for range wantNudges {
				e.settle()
				e.expectMessage(wantText, false)
			}
			e.settle()
			e.expectMessage("/workflow-next --auto", true)
			if len(e.messages()) != base+wantNudges+1 {
				t.Fatal(e.messages()[base:])
			}
			if st := e.readState(run); st.Outcome != workflow.OutcomeBlocked {
				t.Fatalf("state after the repair budget = %+v", st)
			}
			_, err = e.execute("workflow_control", `{"action":"Pause"}`)
			if provider == "anthropic" {
				if err == nil {
					t.Fatal("accepted Pause")
				}
			} else {
				must(t, err)
			}
			_, err = e.execute("workflow_handoff", `{"markdown":"result","outcome":"bogus"}`)
			expectError(t, err, workflow.ErrOutcomeInvalid)
			_, err = e.execute("workflow_handoff", `{"markdown":"result","outcome":"Blocked "}`)
			if provider == "anthropic" {
				expectError(t, err, workflow.ErrOutcomeInvalid)
			} else {
				must(t, err)
				if e.readState(run).Outcome != workflow.OutcomeBlocked {
					t.Fatal(e.readState(run))
				}
			}
		})
	}
}

func TestCustomIntentAndNoNudges(t *testing.T) {
	cfg := endmintest.TestPrefs()
	cfg.Presets = []modelconfig.Preset{{Name: "custom", Match: []string{"*"}, MaxNudges: new(0), IntentVerbs: []string{"harden"}}}
	e := newEnvWithModels(t, cfg)
	res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: "harden the auth middleware against replay attacks", Source: "interactive"})
	if res.Action != engine.InputHandled || res.SendAfter == nil {
		t.Fatal(res)
	}
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	e.beginStage()
	base := len(e.messages())
	e.settle()
	if len(e.messages()) != base+1 {
		t.Fatal(e.lastMessage())
	}
	e.expectMessage("/workflow-next --auto", true)
	st := e.readState(e.runID())
	if st.Outcome != workflow.OutcomeBlocked {
		t.Fatalf("state = %+v, want a synthetic blocked handoff", st)
	}
	if got := e.readFile(e.store.ArtifactPath(e.runID(), workflow.StageResearch)); !strings.Contains(got, engine.SyntheticBlockedBody) {
		t.Fatalf("research.md = %q", got)
	}
}
