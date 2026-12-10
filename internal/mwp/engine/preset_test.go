package engine_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/engine"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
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
			p := testPrefs().PresetFor(provider, id)
			_, err := e.execute("mwp_start", `{"stage":" Design ","task":"task","context":"findings"}`)
			if provider == "anthropic" {
				if err == nil {
					t.Fatal("accepted padded stage")
				}
				_, err = e.execute("mwp_start", `{"stage":"design","task":"task","context":"findings"}`)
			}
			must(t, err)
			e.settle()
			must(t, e.engine.RunCommand(e.ctx, "mwp", ""))
			e.beginStage()
			run := e.runID()
			tail := strings.Join(append([]string{workflow.KickoffTail}, p.KickoffExtra...), " ")
			if !strings.HasSuffix(e.lastMessage().Text, tail) {
				t.Fatal(e.lastMessage())
			}
			base := len(e.messages())
			wantNudges, wantText := 2, workflow.NudgeText(workflow.StageDesign)
			if provider == "deepseek" {
				wantNudges, wantText = 3, "The Design stage is not finished and no handoff was saved. Do not reply with text only: call the next tool now, and finish by calling mwp_handoff with outcome advance, done, or blocked."
			}
			for range wantNudges {
				e.settle()
				e.expectMessage(wantText, false)
			}
			e.settle()
			if len(e.messages()) != base+wantNudges {
				t.Fatal(e.messages()[base:])
			}
			e.expectNotify("warning", workflow.EndedWithoutHandoffText(workflow.StageDesign))
			_, err = e.execute("mwp_control", `{"action":"Pause"}`)
			if provider == "anthropic" {
				if err == nil {
					t.Fatal("accepted Pause")
				}
			} else {
				must(t, err)
			}
			_, err = e.execute("mwp_handoff", `{"markdown":"result","outcome":"bogus"}`)
			expectError(t, err, workflow.ErrOutcomeInvalid)
			_, err = e.execute("mwp_handoff", `{"markdown":"result","outcome":"Blocked "}`)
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
	cfg := testPrefs()
	cfg.Presets = []modelconfig.Preset{{Name: "custom", Match: []string{"*"}, MaxNudges: new(0), IntentVerbs: []string{"harden"}}}
	e := newEnvWithModels(t, cfg)
	res := e.engine.OnInput(e.ctx, engine.InputEvent{Text: "harden the auth middleware against replay attacks", Source: "interactive"})
	if res.Action != engine.InputHandled || res.SendAfter == nil {
		t.Fatal(res)
	}
	must(t, e.engine.RunCommand(e.ctx, "mwp", ""))
	e.beginStage()
	base := len(e.messages())
	e.settle()
	if len(e.messages()) != base {
		t.Fatal(e.lastMessage())
	}
	e.expectNotify("warning", workflow.EndedWithoutHandoffText(workflow.StageResearch))
}
